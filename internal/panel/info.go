package panel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"404-probe/internal/panelproto"
)

// InfoPath tells the setup command which machine answers and where it is. It
// needs the Worker key, and the Worker never forwards it.
const InfoPath = "/healthz/info"

// WherePath is answered by the Worker itself: where the caller is.
const WherePath = "/.404-probe/where"

// Location is where Cloudflare sees this machine.
type Location struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	City      string  `json:"city,omitempty"`
	Country   string  `json:"country,omitempty"`
}

// Info is the answer of InfoPath.
type Info struct {
	Node      string    `json:"node"`
	Version   string    `json:"version"`
	Time      time.Time `json:"time"`
	Connected bool      `json:"connected"` // the channel to the Server on duty
	Location  *Location `json:"location"`  // null until the first answer
}

func (p *Program) serveInfo(w http.ResponseWriter) {
	connected, _ := p.Connection()
	p.mu.Lock()
	location := p.location
	p.mu.Unlock()
	setNoStore(w)
	writeJSON(w, http.StatusOK, Info{Node: p.o.Config.Node, Version: p.o.Version, Time: p.o.Now().UTC(), Connected: connected, Location: location})
}

// whereLoop asks the Worker where this machine is: at the start until it has an
// answer, then once a day.
func (p *Program) whereLoop() {
	for {
		wait := p.o.WhereRetry
		if location, ok := p.askWhere(p.background); ok {
			p.mu.Lock()
			p.location = location
			p.mu.Unlock()
			wait = 24 * time.Hour
		}
		select {
		case <-p.background.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (p *Program) askWhere(ctx context.Context) (*Location, bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.o.Config.PanelOrigin+WherePath, nil)
	if err != nil {
		return nil, false
	}
	request.Header.Set(panelproto.HeaderWorkerKey, panelproto.WorkerKeyText(p.o.Config.WorkerKey))
	response, err := p.public.Do(request)
	if err != nil {
		return nil, false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, false
	}
	var answer struct{ Latitude, Longitude, City, Country string }
	if json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&answer) != nil {
		return nil, false
	}
	latitude, errLatitude := strconv.ParseFloat(answer.Latitude, 64)
	longitude, errLongitude := strconv.ParseFloat(answer.Longitude, 64)
	if errLatitude != nil || errLongitude != nil || !(latitude >= -90 && latitude <= 90) || !(longitude >= -180 && longitude <= 180) {
		return nil, false
	}
	return &Location{Latitude: latitude, Longitude: longitude, City: answer.City, Country: answer.Country}, true
}
