// Package panelproto is what the nearby panel program and the Server agree on:
// the configuration file, the signed requests between them, the channel events
// and which paths may cross.
package panelproto

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"404-probe/internal/webdomain"
)

// Config is the file both programs read. The Server uses only Node, the two
// public addresses and PeerKey, so a copy holding just those is enough for it.
type Config struct {
	Node        string `json:"node"`
	Label       string `json:"label,omitempty"`
	Listen      string `json:"listen,omitempty"`
	Server      string `json:"server,omitempty"` // the local Server, http on loopback
	AgentOrigin string `json:"agent_origin"`
	PanelOrigin string `json:"panel_origin"`
	WorkerKey   Key    `json:"worker_key,omitempty"`
	PeerKey     Key    `json:"peer_key"`
	SessionKey  Key    `json:"session_key,omitempty"`
	StateDir    string `json:"state_dir,omitempty"`
}

// Key is 32 bytes, base64 in the file.
type Key []byte

func (k Key) MarshalJSON() ([]byte, error) {
	return json.Marshal(base64.RawURLEncoding.EncodeToString(k))
}

func (k *Key) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	if text == "" {
		*k = nil
		return nil
	}
	value, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(value) != 32 {
		return errors.New("a panel key must be 32 bytes of base64")
	}
	*k = value
	return nil
}

var nodeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)

// Load reads the file and refuses one that others can read or write.
func Load(path string) (Config, error) {
	var config Config
	info, err := os.Lstat(path)
	if err != nil {
		return config, fmt.Errorf("read panel configuration: %w", err)
	}
	if !info.Mode().IsRegular() {
		return config, errors.New("panel configuration must be a regular file")
	}
	// Group read is allowed so that root can hand the file to the panel user.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0037 != 0 {
		return config, errors.New("panel configuration must not be writable by its group or readable by others (0600 or 0640)")
	}
	file, err := os.Open(path)
	if err != nil {
		return config, fmt.Errorf("read panel configuration: %w", err)
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil || decoder.Decode(new(any)) != io.EOF {
		return Config{}, errors.New("invalid panel configuration JSON")
	}
	return config, config.validateShared()
}

func (c *Config) validateShared() error {
	if !nodeName.MatchString(c.Node) || len(c.PeerKey) != 32 {
		return errors.New("panel configuration needs a node name and the peer key")
	}
	for _, origin := range []*string{&c.AgentOrigin, &c.PanelOrigin} {
		parsed, err := webdomain.ParsePublicOrigin(*origin, true)
		if err != nil {
			return errors.New("panel and Agent addresses must be https origins")
		}
		*origin = parsed.String()
	}
	if c.AgentOrigin == c.PanelOrigin {
		return errors.New("the panel address and the Agent address must differ")
	}
	return nil
}

// ValidatePanel checks what only the panel program needs.
func (c *Config) ValidatePanel() error {
	if err := c.validateShared(); err != nil {
		return err
	}
	if len(c.WorkerKey) != 32 || len(c.SessionKey) != 32 {
		return errors.New("panel configuration needs the Worker and session keys")
	}
	if c.Label == "" || len(c.Label) > 64 || strings.ContainsAny(c.Label, "\r\n\x00") {
		return errors.New("panel configuration needs a display name")
	}
	if !loopbackAddress(c.Listen) {
		return errors.New("the panel program listens on loopback only")
	}
	server, err := url.Parse(c.Server)
	if err != nil || server.Scheme != "http" || !webdomain.LoopbackHost(server.Hostname()) || server.Path != "" && server.Path != "/" || server.RawQuery != "" {
		return errors.New("the local Server address must be http on loopback")
	}
	c.Server = "http://" + server.Host
	if !filepath.IsAbs(c.StateDir) {
		return errors.New("panel configuration needs an absolute state directory")
	}
	return nil
}

func loopbackAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	return err == nil && webdomain.LoopbackHost(host)
}
