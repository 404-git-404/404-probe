package server

// What the panel program serves itself, taken from here so that both look and
// behave the same.

import (
	"io/fs"
	"net/http"

	"404-probe/web"
)

// PanelStatic serves the embedded pages and assets with the Server's headers.
type PanelStatic struct{ assets *staticAssets }

func NewPanelStatic() (*PanelStatic, error) {
	static, err := fs.Sub(web.Files, "static")
	if err != nil {
		return nil, err
	}
	assets, err := newStaticAssets(static)
	if err != nil {
		return nil, err
	}
	return &PanelStatic{assets}, nil
}

// Has reports whether this build holds the path.
func (s *PanelStatic) Has(path string) bool {
	if _, ok := s.assets.pages[path]; ok {
		return true
	}
	if _, ok := s.assets.immutable[path]; ok {
		return true
	}
	_, ok := s.assets.legacy[path]
	return ok
}

func (s *PanelStatic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setWebNoStore(w)
	s.assets.ServeHTTP(w, r)
}

// RenderLogin writes the login page; csrfToken goes into its form.
func RenderLogin(w http.ResponseWriter, status int, csrfToken string, failed, expired, busy bool) {
	setWebNoStore(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = loginTemplate.Execute(w, webLoginPageView{CSRFToken: csrfToken, Failed: failed, Expired: expired, Busy: busy})
}
