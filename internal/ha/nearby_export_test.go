//go:build linux

package ha

// A pair as the nearby commands see it, for their tests in package ha_test:
// two machines' configurations, the lease and their reports on a fake R2. No
// daemon runs.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/storage"
)

type NearbyPairing struct {
	t        *testing.T
	r2       *fakeR2
	endpoint string
	key      string
	public   string
}

func NewNearbyPairing(t *testing.T) *NearbyPairing {
	t.Helper()
	p := &NearbyPairing{t: t, r2: &fakeR2{objects: map[string]fakeObject{}, gets: map[string]int{}, puts: map[string]int{}}}
	server := httptest.NewServer(p.r2)
	t.Cleanup(server.Close)
	p.endpoint = server.URL
	p.key = filepath.Join(t.TempDir(), "identity")
	public, err := Keygen(p.key)
	must(t, err)
	p.public = public
	return p
}

func (p *NearbyPairing) config(node, origin, identity string) Config {
	return Config{Node: node, R2: backup.R2Config{
		Destination: backup.Destination{Endpoint: p.endpoint, Bucket: "test-bucket", Prefix: "ha"},
		Credentials: backup.Credentials{AccessKey: "ak", SecretKey: "sk"}},
		Recipients: []string{p.public}, IdentityFile: identity, PublicOrigin: origin}
}

// Install writes a machine's HA configuration and identity below root.
func (p *NearbyPairing) Install(root, node, origin string) {
	p.t.Helper()
	paths := Paths{Root: root}
	must(p.t, os.MkdirAll(paths.at(haConfigDir), 0750))
	identity, err := os.ReadFile(p.key)
	must(p.t, err)
	must(p.t, os.WriteFile(paths.at(haIdentityFile), identity, 0600))
	must(p.t, writeLocalJSON(paths.at(haConfigFile), p.config(node, origin, paths.at(haIdentityFile))))
}

func (p *NearbyPairing) store() *LeaseStore {
	p.t.Helper()
	store, err := OpenLeaseStore(p.config("test", "https://agent.example.com", p.key))
	must(p.t, err)
	return store
}

// SetLease names the machine on duty and its standby.
func (p *NearbyPairing) SetLease(holder, standby string) {
	p.t.Helper()
	ctx := context.Background()
	store := p.store()
	l := Lease{Format: formatVersion, Home: holder, Holder: holder, Standby: standby, Term: 1, RenewedAt: time.Now().UTC(),
		Version: "v2.0.0", Schema: storage.SupportedSchemaVersion()}
	etag := ""
	if _, current, err := store.Read(ctx); err == nil {
		etag = current
	}
	must(p.t, store.writeLease(ctx, etag, l))
}

// SetHandoff records a pending planned handover request on the fake R2.
func (p *NearbyPairing) SetHandoff(to string, term uint64) {
	p.t.Helper()
	p.SetHandoffAt(to, term, time.Now().UTC())
}

// SetHandoffAt is SetHandoff with the time the request says it was made.
func (p *NearbyPairing) SetHandoffAt(to string, term uint64, requested time.Time) {
	p.t.Helper()
	ctx := context.Background()
	store := p.store()
	var prior handoff
	etag, _ := store.read(ctx, "handoff", &prior)
	must(p.t, store.write(ctx, "handoff", etag, handoff{To: to, Term: term, Nonce: "test-nonce", RequestedAt: requested}))
}

// ClearHandoff removes any pending planned handover request on the fake R2.
func (p *NearbyPairing) ClearHandoff() {
	p.t.Helper()
	p.r2.mu.Lock()
	delete(p.r2.objects, "ha/handoff")
	p.r2.mu.Unlock()
}

// Report is a machine's own report: its clock is off by clock, and it was
// written age ago.
func (p *NearbyPairing) Report(node, version string, clock, age time.Duration) {
	p.t.Helper()
	store := p.store()
	stored := time.Now().Add(-age).UTC()
	must(p.t, putJSON(context.Background(), store.settings, "nodes/"+node, nil,
		nodeState{Role: "standby", Version: version, Updated: stored.Add(clock)}))
	p.r2.mu.Lock()
	defer p.r2.mu.Unlock()
	for name, object := range p.r2.objects {
		if name == "ha/nodes/"+node {
			object.headers.Set(storedHeader, stored.Format(http.TimeFormat))
		}
	}
}

func (p *NearbyPairing) SetOffline(offline bool) {
	p.r2.mu.Lock()
	defer p.r2.mu.Unlock()
	p.r2.offline = offline
}

// Objects are the names under the pair's prefix.
func (p *NearbyPairing) Objects() []string {
	p.r2.mu.Lock()
	defer p.r2.mu.Unlock()
	var names []string
	for name := range p.r2.objects {
		names = append(names, name)
	}
	return names
}

// Stored is every byte on the fake R2.
func (p *NearbyPairing) Stored() []byte {
	p.r2.mu.Lock()
	defer p.r2.mu.Unlock()
	var all []byte
	for _, object := range p.r2.objects {
		all = append(all, object.data...)
	}
	return all
}

// CorruptObject overwrites an object under the pair's prefix with broken bytes.
func (p *NearbyPairing) CorruptObject(key string) {
	p.r2.mu.Lock()
	defer p.r2.mu.Unlock()
	p.r2.objects["ha/"+key] = fakeObject{data: []byte("corrupt-not-age-ciphertext"), etag: `"corrupt"`, headers: http.Header{}}
}
