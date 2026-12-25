package ha

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"
)

var pingClient = http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// publicPing asks the public address once who serves it.
func publicPing(ctx context.Context, origin string) (term uint64, status int, reached bool, err error) {
	endpoint, err := url.JoinPath(origin, "api/v1/ha/ping")
	if err != nil {
		return 0, 0, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, 0, false, err
	}
	req.Header.Set("Cache-Control", "no-store")
	res, err := pingClient.Do(req)
	if err != nil {
		return 0, 0, false, err
	}
	defer res.Body.Close()
	var reply struct {
		Term uint64 `json:"term"`
	}
	decoder := json.NewDecoder(io.LimitReader(res.Body, 1024))
	decoder.DisallowUnknownFields()
	if res.StatusCode == http.StatusOK && decoder.Decode(&reply) == nil && decoder.Decode(new(any)) == io.EOF {
		return reply.Term, res.StatusCode, true, nil
	}
	return 0, res.StatusCode, true, nil
}

// publicTerm asks the public address once which term is serving it.
func publicTerm(ctx context.Context, origin string) (term uint64, reached bool, err error) {
	term, _, reached, err = publicPing(ctx, origin)
	return term, reached, err
}

func publicServing(ctx context.Context, origin string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for range 3 {
		term, reached, _ := publicTerm(ctx, origin)
		if reached && term > 0 {
			return true
		}
	}
	return false
}

// probePublic asks the public address who serves it: the highest term a pair
// answers with, and whether a single Server, which has no ping, answers.
func probePublic(ctx context.Context, origin string) (term uint64, alone bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for range 3 {
		answered, status, reached, _ := publicPing(ctx, origin)
		if reached && answered > 0 {
			term = max(term, answered)
		} else if reached && status == http.StatusNotFound {
			alone = true
		}
	}
	return term, alone
}

// publicAlone reports whether the address is answered by a Server that is not
// part of a pair, which has no ping of its own.
func publicAlone(ctx context.Context, origin string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, status, reached, _ := publicPing(ctx, origin)
	return reached && status == http.StatusNotFound
}

// Cutover times how long the panel is away during a takeover.
type Cutover struct {
	done chan cutoverResult
}

type cutoverResult struct {
	away time.Duration
	term uint64
}

// WatchCutover must start before the takeover is requested.
func WatchCutover(ctx context.Context, config Config) (*Cutover, error) {
	leases, err := OpenLeaseStore(config)
	if err != nil {
		return nil, err
	}
	l, _, err := leases.Read(ctx)
	if err != nil {
		return nil, unreadable(err, "现在读不到 R2，稍后再试")
	}
	return watchTerm(ctx, config.PublicOrigin, l.Term, time.Second/2), nil
}

func watchTerm(ctx context.Context, origin string, old uint64, every time.Duration) *Cutover {
	c := &Cutover{done: make(chan cutoverResult, 1)}
	last := time.Now()
	go func() {
		for ctx.Err() == nil {
			term, _, err := publicTerm(ctx, origin)
			switch {
			case err == nil && term > old:
				c.done <- cutoverResult{time.Since(last), term}
				return
			case err == nil && term > 0:
				last = time.Now()
			}
			pause(ctx, every)
		}
	}()
	return c
}

// Wait returns once the public address answers with a newer term.
func (c *Cutover) Wait(ctx context.Context) (time.Duration, uint64, error) {
	select {
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	case result := <-c.done:
		return result.away, result.term, nil
	}
}
