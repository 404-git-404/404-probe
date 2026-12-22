package ha

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"time"
)

const (
	blockedDuplicate = "duplicate"
	blockedOldData   = "old_data"
)

// The database may trail the record by this much before it counts as restored.
const oldDataLimit = 10 * time.Minute

// ownerRecord proves that this installation wrote the lease last. It lives next
// to the database, and a token is stored here before it is sent to R2. A copy
// of the machine holds the same record until the two write differently; the
// conditional write then lets only one of them go on.
//
// There is at most one unresolved token: every lease body is unique, so once a
// read shows another ETag, an earlier write has either landed or never will.
type ownerRecord struct {
	Term      uint64 `json:"term"`
	Confirmed string `json:"confirmed,omitempty"`
	Pending   string `json:"pending,omitempty"`
	PendingOn string `json:"pending_on,omitempty"`
	// AgentSeen is the newest device report, in milliseconds.
	AgentSeen int64 `json:"agent_seen,omitempty"`
	// Instance is the boot that the daemon last cleared to run the Server.
	Instance string `json:"instance,omitempty"`
	// Served is set once this term has been public here.
	Served bool `json:"served,omitempty"`
	// Blocked stops everything until a forced takeover or ha leave.
	Blocked string `json:"blocked,omitempty"`
}

func (r ownerRecord) blockedError() error {
	switch r.Blocked {
	case "":
		return nil
	case blockedOldData:
		return ErrDatabaseOld
	}
	return ErrDuplicate
}

func (r ownerRecord) owns(l Lease) bool {
	return l.Term == r.Term && l.OwnerToken != "" && (l.OwnerToken == r.Confirmed || l.OwnerToken == r.Pending)
}

// next returns the token for a write conditioned on etag, which read l. The
// caller stores the record before sending.
func (r *ownerRecord) next(l Lease, etag string, term uint64) string {
	if r.Term != term {
		*r = ownerRecord{Term: term, Instance: r.Instance}
	}
	if r.Pending != "" && r.PendingOn == etag {
		return r.Pending
	}
	if r.owns(l) {
		r.Confirmed = l.OwnerToken
	}
	r.Pending, r.PendingOn = rand.Text(), etag
	return r.Pending
}

type ownerFile struct {
	path string
	uid  int // the Server user when the daemon writes as root
}

func ownerFor(database string, uid int) ownerFile {
	return ownerFile{database + ".ha-owner", uid}
}

// load returns a zero record if there is none yet.
func (f ownerFile) load() (ownerRecord, bool, error) {
	var r ownerRecord
	data, err := readLimitedFile(f.path, configLimit)
	if errors.Is(err, os.ErrNotExist) {
		return r, false, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err != nil {
		return ownerRecord{}, false, errors.Join(errors.New("无法读取本机租约记录"), err)
	}
	return r, true, nil
}

func (f ownerFile) save(r ownerRecord) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := replaceFileOwned(f.path, data, 0600, f.uid); err != nil {
		return errors.Join(errors.New("无法保存本机租约记录"), err)
	}
	return nil
}

func (f ownerFile) remove() error { return removeDurably(f.path) }
