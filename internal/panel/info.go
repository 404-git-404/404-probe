package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// answer, then once a day. The first tries are close together, because the
// program starts seconds after the Worker's route is made.
func (p *Program) whereLoop() {
	first := min(5*time.Second, p.o.WhereRetry)
	retry, told := first, false
	for {
		wait := retry
		location, err := p.askWhere(p.background)
		switch {
		case err == nil:
			p.mu.Lock()
			p.location = location
			p.mu.Unlock()
			wait, retry, told = 24*time.Hour, first, false
		case p.background.Err() == nil:
			if !told && retry >= p.o.WhereRetry {
				p.log.Warn("cannot ask the Worker where this machine is", "error", err)
				told = true
			}
			retry = min(2*retry, p.o.WhereRetry)
		}
		select {
		case <-p.background.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (p *Program) askWhere(ctx context.Context) (*Location, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.o.Config.PanelOrigin+WherePath, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set(panelproto.HeaderWorkerKey, panelproto.WorkerKeyText(p.o.Config.WorkerKey))
	response, err := p.public.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", response.StatusCode)
	}
	var answer struct{ Latitude, Longitude, City, Country string }
	if json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&answer) != nil {
		return nil, errors.New("the answer is not JSON")
	}
	latitude, errLatitude := strconv.ParseFloat(answer.Latitude, 64)
	longitude, errLongitude := strconv.ParseFloat(answer.Longitude, 64)
	if errLatitude != nil || errLongitude != nil || !(latitude >= -90 && latitude <= 90) || !(longitude >= -180 && longitude <= 180) {
		return nil, errors.New("the answer has no position")
	}
	return &Location{Latitude: latitude, Longitude: longitude, City: answer.City, Country: answer.Country}, nil
}
