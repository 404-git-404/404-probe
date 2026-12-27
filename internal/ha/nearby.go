package ha

// What the nearby panel needs from the pair: sealed objects under its prefix,
// what each machine last reported, and where the connector's tunnel is. None of
// it writes the lease or takes part in replication, handoff or takeover.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"404-probe/internal/backup"
)

// NearbyHooks is what the pair's commands tell the nearby panel. It is nil where
// there is none.
type NearbyHooks interface {
	// Guard refuses to end a pair while the nearby panel is still on.
	Guard(context.Context) error
	// Install adds what lets this machine follow the nearby settings.
	Install(context.Context) error
	// Remove deletes this machine's part and says what is left elsewhere. over
	// means the pair itself is ending, not just this standby leaving it.
	Remove(ctx context.Context, over bool) error
	// Joined and Forgot say what to do after the pair changed.
	Joined(context.Context)
	Forgot(context.Context, string)
}

func (s *Setup) nearbyInstall(ctx context.Context) {
	if s.Nearby == nil {
		return
	}
	if err := s.Nearby.Install(ctx); err != nil {
		s.Console.Printf("就近访问的定时任务没有装好（不影响主备）：%v", err)
	}
}

func (s *Setup) nearbyRemove(ctx context.Context, over bool) error {
	if s.Nearby == nil {
		return nil
	}
	if err := s.Nearby.Remove(ctx, over); err != nil {
		s.Console.Printf("清理就近访问时出错（不影响退出主备）：%v", err)
	}
	return nil
}

// ErrSealedChanged means someone else wrote the object in between.
var ErrSealedChanged = errors.New("R2 上的记录刚被别处改过")

const sealedLimit = 1 << 20

// SealedGet reads an object written by SealedPut. A missing object is
// backup.ErrObjectMissing. stamp is when R2 stored it, by R2's clock.
func (s *LeaseStore) SealedGet(ctx context.Context, key string) (data []byte, etag string, stamp time.Time, err error) {
	// The headers of the same request that brings the bytes.
	recorder := &headerRecorder{objectStore: s.objects}
	settings := s.settings
	settings.objects = recorder
	err = decryptObject(ctx, settings, key, func(in io.Reader) error {
		var readErr error
		data, readErr = readLimited(in, sealedLimit)
		return readErr
	})
	if err != nil {
		return nil, "", time.Time{}, err
	}
	stamp, _ = http.ParseTime(recorder.header.Get("Last-Modified"))
	return data, recorder.header.Get("ETag"), stamp, nil
}

type headerRecorder struct {
	objectStore
	header http.Header
}

func (r *headerRecorder) Get(ctx context.Context, key string) (io.ReadCloser, http.Header, error) {
	body, header, err := r.objectStore.Get(ctx, key)
	r.header = header
	return body, header, err
}

// SealedPut writes data encrypted to the cluster's recipients. etag is the one
// of the object being replaced, "" when there must be none, and "*" to write
// whatever is there. It returns the new ETag.
func (s *LeaseStore) SealedPut(ctx context.Context, key, etag string, data []byte) (string, error) {
	object, err := stageObject(ctx, "", s.settings, func(int64) error { return nil }, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
	if err != nil {
		return "", err
	}
	defer object.remove()
	headers := http.Header{}
	switch etag {
	case "*":
	case "":
		headers.Set("If-None-Match", "*")
	default:
		headers.Set("If-Match", etag)
	}
	putErr := object.put(ctx, s.settings, key, headers)
	// The reply may be lost; what counts is what is there now.
	current, headErr := s.objects.Head(ctx, key)
	if headErr == nil && sealTerm(current) == 0 && current.Get(contentSHAHeader) == object.plainSHA {
		return current.Get("ETag"), nil
	}
	if errors.Is(putErr, backup.ErrObjectPrecondition) {
		return "", ErrSealedChanged
	}
	return "", errors.Join(putErr, headErr, errors.New("没有写进 R2"))
}

// SealedDelete removes an object; one that is already gone is fine.
func (s *LeaseStore) SealedDelete(ctx context.Context, key string) error {
	err := s.objects.Delete(ctx, key, "")
	if errors.Is(err, backup.ErrObjectMissing) {
		return nil
	}
	return err
}

// SealedList names the objects below prefix.
func (s *LeaseStore) SealedList(ctx context.Context, prefix string) ([]string, error) {
	objects, err := s.objects.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(objects))
	for _, object := range objects {
		if strings.HasPrefix(object.Name, prefix) {
			names = append(names, object.Name)
		}
	}
	return names, nil
}

// Member is what a machine of the pair last reported about itself.
type Member struct {
	Role    string
	Version string
	Updated time.Time // by the machine's clock
	Stamp   time.Time // by R2's clock
}

// Member reads a machine's own report.
func (s *LeaseStore) Member(ctx context.Context, node string) (Member, error) {
	var state nodeState
	headers, err := getJSON(ctx, s.settings, "nodes/"+node, &state)
	if err != nil {
		return Member{}, err
	}
	member := Member{Role: state.Role, Version: state.Version, Updated: state.Updated}
	member.Stamp, _ = http.ParseTime(headers.Get("Last-Modified"))
	return member, nil
}

// TunnelIdentity says which tunnel the local cloudflared service runs, and
// whether it is set up with a token rather than a local configuration file.
func (s *Setup) TunnelIdentity(ctx context.Context) (id string, withToken bool, err error) {
	id, token, err := s.tunnelIdentity(ctx)
	return id, token != "", err
}

// ExecStartFlag reads a flag from the ExecStart a unit definition ends up with.
func ExecStartFlag(definition, name string) string { return flagValue(execStart(definition), name) }

// Configured reports whether this machine is part of a pair.
func Configured(root string) bool {
	_, err := os.Stat(Paths{Root: root}.at(haConfigFile))
	return err == nil
}
