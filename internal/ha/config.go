package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"404-probe/internal/backup"
	"filippo.io/age"
)

const configLimit = 1 << 20

var nodeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)

type Config struct {
	Node         string          `json:"node"`
	Term         uint64          `json:"term,omitempty"`
	R2           backup.R2Config `json:"r2"`
	Recipients   []string        `json:"recipients"`
	IdentityFile string          `json:"identity_file"`
	ServerUnit   string          `json:"server_unit,omitempty"`
	TunnelUnit   string          `json:"cloudflared_unit,omitempty"`
	PublicOrigin string          `json:"public_origin,omitempty"`
}

type settings struct {
	Config
	objects    objectStore
	recipients []age.Recipient
	identity   age.Identity
	binding    string
}

type objectStore interface {
	Get(context.Context, string) (io.ReadCloser, http.Header, error)
	Head(context.Context, string) (http.Header, error)
	Put(context.Context, string, http.Header, io.Reader, int64, string) error
	Delete(context.Context, string, string) error
	List(context.Context, string) ([]backup.ListedObject, error)
}

func LoadConfig(path string) (Config, error) {
	var config Config
	raw, err := readLimitedFile(path, configLimit)
	if err != nil {
		return config, fmt.Errorf("read HA configuration: %w", err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return Config{}, errors.New("invalid HA configuration JSON")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Config{}, errors.New("trailing data in HA configuration")
	}
	if config.IdentityFile != "" && !filepath.IsAbs(config.IdentityFile) {
		config.IdentityFile = filepath.Join(filepath.Dir(path), config.IdentityFile)
	}
	return config, nil
}

func configure(config Config) (settings, error) {
	if config.Term == 0 {
		config.Term = 1
	}
	config.R2.Prefix = strings.Trim(strings.TrimSpace(config.R2.Prefix), "/")
	if !nodeName.MatchString(config.Node) || config.R2.Prefix == "" || len(config.Recipients) < 1 || len(config.Recipients) > 2 || config.IdentityFile == "" {
		return settings{}, errors.New("HA requires a node name, dedicated R2 prefix, one or two recipients, and an identity file")
	}
	objects, err := backup.OpenObjectStore(config.R2)
	if err != nil {
		return settings{}, err
	}
	var recipients []age.Recipient
	for _, key := range config.Recipients {
		recipient, err := age.ParseX25519Recipient(key)
		if err != nil {
			return settings{}, errors.New("invalid HA recipient")
		}
		recipients = append(recipients, recipient)
	}
	f, err := os.Open(config.IdentityFile)
	if err != nil {
		return settings{}, fmt.Errorf("open HA identity file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return settings{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0037 != 0 || info.Size() > 4096 {
		return settings{}, errors.New("HA identity must be a regular private file (0600 or 0640)")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return settings{}, err
	}
	identity, err := age.ParseX25519Identity(strings.TrimSpace(string(raw)))
	if err != nil || !slices.Contains(config.Recipients, identity.Recipient().String()) {
		return settings{}, errors.New("HA identity does not match a configured recipient")
	}
	binding, err := json.Marshal(struct {
		Node       string
		R2         backup.Destination
		Recipients []string
	}{config.Node, config.R2.Destination, config.Recipients})
	if err != nil {
		return settings{}, err
	}
	return settings{config, objects, recipients, identity, digest(binding)}, nil
}

// Keygen never replaces an existing private key. Return only the recipient.
func Keygen(path string) (string, error) {
	key, err := age.GenerateX25519Identity()
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, writeErr := io.WriteString(f, key.String()+"\n")
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return "", err
	}
	return key.Recipient().String(), nil
}

// recipientsOf derives the public key that goes with a cluster key.
func recipientsOf(identity string) ([]string, error) {
	key, err := age.ParseX25519Identity(identity)
	if err != nil {
		return nil, err
	}
	return []string{key.Recipient().String()}, nil
}
