package ha

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"404-probe/internal/backup"
)

type nodeState struct {
	Role         string     `json:"role"`
	Version      string     `json:"version"`
	Schema       int        `json:"schema"`
	Term         uint64     `json:"term"`
	Generation   string     `json:"gen"`
	Sequence     uint64     `json:"seq"`
	LagSeconds   int64      `json:"lag_seconds"`
	LastError    string     `json:"last_error"`
	Updated      time.Time  `json:"updated_at"`
	Generated    time.Time  `json:"generated_at"`
	NeedsBase    bool       `json:"needs_base,omitempty"`
	PendingBytes int64      `json:"pending_bytes,omitempty"`
	Stalled      *time.Time `json:"stalled_since,omitempty"`
	// Broken means the primary is not capturing its writes.
	Broken bool `json:"broken,omitempty"`
	// Instance is the standby's boot, so that a copy of the machine shows up.
	Instance string `json:"instance,omitempty"`
}

func lagSeconds(now, at time.Time) int64 {
	if at.IsZero() {
		return -1
	}
	return max(0, int64(now.Sub(at)/time.Second))
}

type configPackage struct {
	Format int               `json:"format"`
	Files  map[string][]byte `json:"files"`
}

func packConfig(paths map[string]string) ([]byte, error) {
	bundle := configPackage{formatVersion, make(map[string][]byte)}
	for _, name := range backup.ConfigFileNames() {
		path := paths[name]
		if path == "" {
			continue
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && (name == backup.UpdateCheckName || name == backup.EnvironmentName) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("HA config input %s is unavailable", name)
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("HA config input %s is unavailable", name)
		}
		opened, statErr := file.Stat()
		if statErr != nil || !os.SameFile(info, opened) {
			file.Close()
			return nil, fmt.Errorf("HA config input %s changed", name)
		}
		data, err := readLimited(file, backup.StagedFileLimit(name))
		file.Close()
		if err != nil {
			return nil, fmt.Errorf("read HA config input %s: %w", name, err)
		}
		if name == backup.EnvironmentName {
			var filtered []byte
			for _, line := range bytes.Split(data, []byte("\n")) {
				line = bytes.TrimSpace(line)
				if bytes.HasPrefix(line, []byte("PROBE_404_WEB_PUBLIC_ORIGIN=")) {
					filtered = append(append(filtered, line...), '\n')
				}
			}
			data = filtered
		}
		bundle.Files[name] = data
	}
	return json.Marshal(bundle)
}

func validateConfigPackage(raw []byte) error {
	var bundle configPackage
	if json.Unmarshal(raw, &bundle) != nil || bundle.Format != formatVersion || bundle.Files == nil {
		return errors.New("invalid HA configuration package")
	}
	for name, data := range bundle.Files {
		if name == backup.DatabaseName || backup.StagedFileLimit(name) == 0 || int64(len(data)) > backup.StagedFileLimit(name) {
			return errors.New("invalid file in HA configuration package")
		}
	}
	return nil
}

func (p *Primary) uploadConfig(ctx context.Context) error {
	p.configMu.Lock()
	defer p.configMu.Unlock()
	if err := p.fresh(); err != nil {
		return err
	}
	raw, err := packConfig(p.paths)
	if err != nil {
		return err
	}
	sum := digest(raw)
	if p.confirmedConfig == sum {
		return nil
	}
	key := configKey(p.Term)
	current, err := p.objects.Head(ctx, key)
	condition := make(http.Header)
	switch {
	case errors.Is(err, backup.ErrObjectMissing):
		condition.Set("If-None-Match", "*")
	case err != nil:
		return err
	default:
		etag := current.Get("ETag")
		if etag == "" {
			return errors.New("invalid HA configuration ETag")
		}
		condition.Set("If-Match", etag)
	}
	object, err := stageObject(ctx, p.journal.dir, p.settings, p.space, func(out io.Writer) error {
		_, err := out.Write(raw)
		return err
	})
	if err != nil {
		return err
	}
	defer object.remove()
	// A matching remote digest alone cannot disprove a pending overwrite.
	// Use a successful conditional PUT even if the old bytes match after a restart.
	p.confirmedConfig = ""
	if err := object.put(ctx, p.settings, key, condition); err != nil {
		return err
	}
	p.confirmedConfig = sum
	return nil
}

func (p *Primary) metadataLoop(ctx context.Context) {
	ticker := time.NewTicker(statusInterval)
	defer ticker.Stop()
	var cleanedGen string
	for ctx.Err() == nil {
		reportCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		p.mu.Lock()
		local := p.journal.state
		now := p.now().UTC()
		state := nodeState{
			Role: "primary", Version: p.version, Schema: p.schema, Term: p.Term, Updated: now,
			Generation: local.Head.Generation, Sequence: local.Sequence, LagSeconds: lagSeconds(now, local.LastSegment),
			LastError: errorText(errors.Join(p.localErr, p.publishErr, p.metaErr)), Generated: local.LastSegment,
			PendingBytes: local.Bytes, Stalled: p.stalled(), Broken: local.Broken,
		}
		p.mu.Unlock()
		statusErr := putJSON(reportCtx, p.settings, "nodes/"+p.Node, nil, state)
		cancel()
		configCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		configErr := p.uploadConfig(configCtx)
		cancel()
		var cleanErr error
		var repairErr error
		if !local.Broken {
			watchCtx, cancel := context.WithTimeout(ctx, operationTimeout)
			repairErr = p.checkReplicaRepair(watchCtx, local.Head)
			cancel()
		}
		if !local.Broken && local.Head.Generation != cleanedGen {
			cleanCtx, cancel := context.WithTimeout(ctx, operationTimeout)
			var done bool
			done, cleanErr = p.cleanOld(cleanCtx, local.Head)
			cancel()
			if done {
				cleanedGen = local.Head.Generation
			}
		}
		p.mu.Lock()
		p.metaErr = errors.Join(statusErr, configErr, repairErr, cleanErr)
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *Primary) checkReplicaRepair(ctx context.Context, active Head) error {
	nodes, err := p.objects.List(ctx, "nodes/")
	if err != nil {
		return err
	}
	var request string
	for _, object := range nodes {
		node := strings.TrimPrefix(object.Name, "nodes/")
		if node == p.Node || !nodeName.MatchString(node) {
			continue
		}
		var status nodeState
		if _, err := getJSON(ctx, p.settings, object.Name, &status); err != nil {
			if errors.Is(err, backup.ErrObjectMissing) {
				continue
			}
			return err
		}
		if status.Role == "standby" && status.Generation == active.Generation &&
			status.Term == active.Term && status.NeedsBase {
			request = active.Generation
			break
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.journal.state.Head.Generation == active.Generation {
		p.repairGen = request
	}
	return nil
}

func (p *Primary) cleanOld(ctx context.Context, active Head) (bool, error) {
	if err := p.fresh(); err != nil {
		return false, err
	}
	current, _, err := readHead(ctx, p.settings)
	if err != nil || current.Generation != active.Generation || current.Term != active.Term {
		return false, err
	}
	eligible := p.now().Sub(current.Published) >= time.Hour
	if !eligible {
		nodes, err := p.objects.List(ctx, "nodes/")
		if err != nil {
			return false, err
		}
		for _, object := range nodes {
			node := strings.TrimPrefix(object.Name, "nodes/")
			if node == p.Node || !nodeName.MatchString(node) {
				continue
			}
			var status nodeState
			if _, err := getJSON(ctx, p.settings, object.Name, &status); err == nil &&
				status.Role == "standby" && !status.NeedsBase &&
				status.Generation == current.Generation && status.Term == current.Term {
				eligible = true
				break
			}
		}
	}
	if !eligible {
		return false, nil
	}
	objects, err := p.objects.List(ctx, "gen/")
	if err != nil {
		return false, err
	}
	for _, object := range objects {
		gen, name, ok := strings.Cut(strings.TrimPrefix(object.Name, "gen/"), "/")
		if !ok || !generationName.MatchString(gen) || gen >= active.Generation || object.ETag == "" ||
			(name != "base" && !validSegmentName(name)) {
			continue
		}
		if err := p.objects.Delete(ctx, object.Name, object.ETag); err != nil && !errors.Is(err, backup.ErrObjectMissing) {
			return false, err
		}
	}
	if current.Term > 2 {
		objects, err := p.objects.List(ctx, "config/")
		if err != nil {
			return false, err
		}
		for _, object := range objects {
			term, err := strconv.ParseUint(strings.TrimPrefix(object.Name, "config/"), 10, 64)
			if err != nil || term == 0 || term >= current.Term-1 || object.Name != configKey(term) || object.ETag == "" {
				continue
			}
			if err := p.objects.Delete(ctx, object.Name, object.ETag); err != nil && !errors.Is(err, backup.ErrObjectMissing) {
				return false, err
			}
		}
	}
	return true, nil
}
