package panel

import (
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	codeLost    = "panel_upstream_lost"
	codeUnknown = "outcome_unknown"
	codeExpired = "request_expired"

	lostRead   = "当班机失联，暂时看不到这部分"
	lostChange = "当班机失联，暂时不能修改"
)

func errorBody(code, message string) []byte {
	data, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message}})
	return data
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(errorBody(code, message), '\n'))
}

func writeLost(w http.ResponseWriter, change bool) {
	message := lostRead
	if change {
		message = lostChange
	}
	writeError(w, http.StatusServiceUnavailable, codeLost, message)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// writeBody sends a JSON body the panel holds, compressed when it is worth it.
func writeBody(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Add("Vary", "Accept-Encoding")
	if len(body) > 1024 && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		writer, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		_, _ = writer.Write(body)
		_ = writer.Close()
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, parameters, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			return !strings.Contains(strings.ReplaceAll(parameters, " ", ""), "q=0,") && strings.ReplaceAll(parameters, " ", "") != "q=0"
		}
	}
	return false
}
