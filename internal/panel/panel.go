// Package panel is the nearby panel program: it serves the pages, the overview,
// the live numbers, the card graphs and the device details close to the user,
// and passes everything else to the Server that is on duty. It opens no
// database and holds neither R2 credentials nor the HA identity.
package panel

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"404-probe/internal/panelproto"
	"404-probe/internal/server"
)

// Options configures a Program. Zero durations take the values of the design;
// only tests change them.
type Options struct {
	Config  panelproto.Config
	Version string
	Commit  string
	Logger  *slog.Logger
	Now     func() time.Time

	PingEvery      time.Duration // ask the local Server whether it is on duty
	ChannelTimeout time.Duration // silence after which the channel is lost
	MaxMutationAge time.Duration // of a change, counted from the Worker
	Tick           time.Duration // background refresh
	PageWindow     time.Duration // after a page: kept results may be given
	DetailFresh    time.Duration // a device detail may always be this old
	WhereRetry     time.Duration // until the Worker has said where this machine is

	// Public reaches the panel address; the default is the usual HTTPS.
	Public http.RoundTripper
}

func defaults(o *Options) {
	set := func(d *time.Duration, value time.Duration) {
		if *d == 0 {
			*d = value
		}
	}
	set(&o.PingEvery, 5*time.Second)
	set(&o.ChannelTimeout, 15*time.Second)
	set(&o.MaxMutationAge, panelproto.MutationMaxAge)
	set(&o.Tick, time.Second)
	set(&o.PageWindow, 10*time.Second)
	set(&o.DetailFresh, time.Minute)
	set(&o.WhereRetry, time.Minute)
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Program is one panel program. Run keeps it connected; Handler serves it.
type Program struct {
	o      Options
	log    *slog.Logger
	secure bool
	static *server.PanelStatic
	cache  *cache
	state  *stateFiles

	client *http.Client // to a Server; follows no redirect
	public *http.Client // to the panel address

	mu       sync.Mutex
	location *Location // as last told by the Worker
	link     link
	losses   uint64 // times the channel has been lost
	auth     authState
	streams  map[*browserStream]struct{}
	pageAt   map[string]time.Time // session -> last page given
	active   map[string]time.Time // session -> last request
	watched  time.Time            // last request of any logged-in browser
	reported status               // last status sent to the browsers

	passwordSlots chan struct{}
	background    context.Context
	stop          context.CancelFunc
	work          sync.WaitGroup
	closing       bool // under mu: Run is waiting for work to finish
	handler       http.Handler
}

func New(o Options) (*Program, error) {
	defaults(&o)
	if err := o.Config.ValidatePanel(); err != nil {
		return nil, err
	}
	static, err := server.NewPanelStatic()
	if err != nil {
		return nil, err
	}
	state, err := openState(o.Config.StateDir)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 32
	transport.ResponseHeaderTimeout = 30 * time.Second
	// A connection that died silently is found by pinging, not reused until TCP
	// gives up on it.
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 5 * time.Second, PingTimeout: 5 * time.Second}
	p := &Program{o: o, log: o.Logger, secure: strings.HasPrefix(o.Config.PanelOrigin, "https://"), static: static, state: state,
		client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cache:  newCache(o.Now), streams: make(map[*browserStream]struct{}), pageAt: make(map[string]time.Time), active: make(map[string]time.Time),
		passwordSlots: make(chan struct{}, 2)}
	public := o.Public
	if public == nil {
		// Never looked up: the program starts seconds after the panel address is made.
		panelURL, err := url.Parse(o.Config.PanelOrigin)
		if err != nil {
			return nil, err
		}
		names := []string{panelURL.Hostname()}
		public = panelproto.EdgeTransport(func() (string, []string) { return o.Config.AgentOrigin, names })
	}
	p.public = &http.Client{Transport: public, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	p.auth = authState{revoked: make(map[string]int64), changed: make(chan struct{})}
	if err := p.loadState(); err != nil {
		return nil, err
	}
	p.background, p.stop = context.WithCancel(context.Background())
	p.handler = server.SecurityHeaders(http.HandlerFunc(p.serve))
	return p, nil
}

func (p *Program) Handler() http.Handler { return p.handler }

// Run keeps the channel and the kept results up to date until ctx ends.
func (p *Program) Run(ctx context.Context) {
	stop := context.AfterFunc(ctx, p.stop)
	defer stop()
	p.work.Go(p.channelLoop)
	p.work.Go(p.pingLoop)
	p.work.Go(p.refreshLoop)
	p.work.Go(p.whereLoop)
	<-p.background.Done()
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.work.Wait()
}

// spawn runs f in the background. While closing it runs at once instead: the
// canceled context ends it quickly, and nobody is left waiting for it.
func (p *Program) spawn(f func()) {
	p.mu.Lock()
	closing := p.closing
	if !closing {
		p.work.Go(f)
	}
	p.mu.Unlock()
	if closing {
		f()
	}
}

// Connection reports whether the channel to the Server on duty is up, and how
// often it has been lost.
func (p *Program) Connection() (connected bool, losses uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.link.connected, p.losses
}

// Close ends Run and every browser stream.
func (p *Program) Close() {
	p.stop()
	p.kick(func(*browserStream) bool { return true })
}

// Serve runs the program on its configured loopback address until ctx ends.
func Serve(ctx context.Context, o Options) error {
	p, err := New(o)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", p.o.Config.Listen)
	if err != nil {
		return err
	}
	httpServer := &http.Server{Handler: p.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx)
	}()
	result := make(chan error, 1)
	go func() { result <- httpServer.Serve(listener) }()
	p.log.Info("panel program listening", "address", p.o.Config.Listen, "node", p.o.Config.Node)
	select {
	case err = <-result:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	case <-ctx.Done():
	}
	p.Close()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if closeErr := httpServer.Shutdown(shutdown); closeErr != nil {
		_ = httpServer.Close()
	}
	<-done
	return err
}

// LoadOptions reads the configuration file of the panel program.
func LoadOptions(path string) (Options, error) {
	config, err := panelproto.Load(path)
	if err != nil {
		return Options{}, err
	}
	if err := config.ValidatePanel(); err != nil {
		return Options{}, err
	}
	if info, err := os.Stat(config.StateDir); err != nil || !info.IsDir() {
		return Options{}, errors.New("the panel state directory does not exist")
	}
	return Options{Config: config}, nil
}

func setNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

// serve is the only entrance: the Worker key first, then the path as written,
// then only what the panel address is for.
func (p *Program) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(panelproto.HeaderNode, p.o.Config.Node)
	key := r.Header.Values(panelproto.HeaderWorkerKey)
	if len(key) != 1 || subtle.ConstantTimeCompare([]byte(key[0]), []byte(panelproto.WorkerKeyText(p.o.Config.WorkerKey))) != 1 {
		setNoStore(w)
		writeError(w, http.StatusForbidden, "forbidden", "request rejected")
		return
	}
	path, ok := panelproto.CleanPath(r.URL)
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if ok && path == "/healthz" && read {
		setNoStore(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// As written only: the Worker drops this path by how it is spelled.
	if ok && path == InfoPath && r.URL.EscapedPath() == InfoPath && read {
		p.serveInfo(w)
		return
	}
	if !ok || (!panelproto.Web(path) && !(p.mode() == modeMismatch && panelproto.StaticPath(path))) {
		setNoStore(w)
		http.NotFound(w, r)
		return
	}
	switch {
	case path == "/login":
		p.serveLogin(w, r)
	case path == "/logout":
		p.serveLogout(w, r)
	case panelproto.Open(path):
		p.serveOpen(w, r, path)
	case panelproto.Page(path) || panelproto.StaticPath(path) || strings.HasPrefix(path, "/assets/"):
		p.serveStatic(w, r, path)
	case !read:
		p.serveChange(w, r, path)
	default:
		p.serveRead(w, r, path)
	}
}

func (p *Program) serveOpen(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		setNoStore(w)
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch {
	case path == "/favicon.ico":
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusNoContent)
	case path == "/skin.css":
		p.serveSkin(w, r)
	case p.mode() == modeMismatch:
		p.forwardReadPath(w, r, path, panelproto.Identity{Role: panelproto.RoleBackground})
	default:
		p.static.ServeHTTP(w, r)
	}
}

func (p *Program) serveStatic(w http.ResponseWriter, r *http.Request, path string) {
	setNoStore(w)
	session := p.authenticate(w, r)
	if session == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mode := p.mode()
	if panelproto.Page(path) {
		p.mu.Lock()
		p.pageAt[session.ID] = p.o.Now()
		p.mu.Unlock()
	}
	// Another version's pages refer to its own assets; so does an unknown one.
	if mode == modeMismatch || mode != modeLost && !p.static.Has(path) {
		p.forwardRead(w, r, p.identity(session))
		return
	}
	p.static.ServeHTTP(w, r)
}

func (p *Program) serveRead(w http.ResponseWriter, r *http.Request, path string) {
	setNoStore(w)
	session := p.authenticate(w, r)
	if session == nil {
		// The restore page asks this before anyone can log in again.
		if path == "/api/v1/web/backup/restore/outcome" && p.mode() != modeLost {
			p.forwardRead(w, r, panelproto.Identity{Role: panelproto.RoleBackground})
			return
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	switch path {
	case "/api/v1/web/session":
		p.serveSession(w, r, session)
		return
	case "/api/v1/web/panel":
		writeJSON(w, http.StatusOK, p.status())
		return
	case "/api/v1/web/events":
		p.serveEvents(w, r, session)
		return
	}
	mode := p.mode()
	if mode != modeMismatch && r.Method == http.MethodGet {
		if path == panelproto.BatchPath {
			p.serveBatch(w, r, session)
			return
		}
		if read, ok := panelproto.Kept(path, r.URL.RawQuery); ok {
			p.serveKept(w, r, session, read)
			return
		}
	}
	if mode == modeLost {
		writeLost(w, false)
		return
	}
	p.forwardRead(w, r, p.identity(session))
}
