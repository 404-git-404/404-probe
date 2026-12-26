package ha

import (
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"filippo.io/age"
)

// PanelKeys are the three secrets of the nearby panel. Both machines hold the
// same HA identity, so both derive the same keys; the panel program is given the
// keys and never the identity.
type PanelKeys struct {
	Worker  []byte // the Worker proves itself to the panel program
	Peer    []byte // the panel program and the Server of either machine
	Session []byte // signed sessions, login tokens and CSRF tokens
}

const (
	panelWorkerLabel  = "404-probe/panel/worker/v1"
	panelPeerLabel    = "404-probe/panel/peer/v1"
	panelSessionLabel = "404-probe/panel/session/v1"
)

// DerivePanelKeys reads the identity named by the configuration and derives the
// panel keys with HKDF-SHA256, one label per key.
func DerivePanelKeys(config Config) (PanelKeys, error) {
	info, err := os.Stat(config.IdentityFile)
	if err != nil {
		return PanelKeys{}, errors.New("open HA identity file")
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return PanelKeys{}, errors.New("HA identity must be a regular file")
	}
	file, err := os.Open(config.IdentityFile)
	if err != nil {
		return PanelKeys{}, errors.New("open HA identity file")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return PanelKeys{}, err
	}
	identity, err := age.ParseX25519Identity(strings.TrimSpace(string(raw)))
	if err != nil || !slices.Contains(config.Recipients, identity.Recipient().String()) {
		return PanelKeys{}, errors.New("HA identity does not match a configured recipient")
	}
	var keys PanelKeys
	for label, out := range map[string]*[]byte{panelWorkerLabel: &keys.Worker, panelPeerLabel: &keys.Peer, panelSessionLabel: &keys.Session} {
		if *out, err = hkdf.Key(sha256.New, []byte(identity.String()), nil, label, sha256.Size); err != nil {
			return PanelKeys{}, err
		}
	}
	return keys, nil
}
