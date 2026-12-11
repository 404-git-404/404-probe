package protocol

import (
	"encoding/json"
	"errors"
)

const (
	OutboundTrafficHeader = "X-404-Probe-Outbound-Traffic"
	OutboundDelayHeader   = "X-404-Probe-Outbound-Delay"
	OutboundIntervalMS    = 2000
	MaxOutboundEdges      = 512
	MaxOutboundDelayNames = 64
	// Allow escaped graph tags in the 512-edge sample and the delay report.
	MaxCanvasClaimBytes = 4 << 20
	CanvasControlHeader = "X-404-Probe-Canvas-Control"
)

type OutboundEdge struct {
	From    string `json:"from"`
	To      string `json:"to"`
	UpBPS   uint64 `json:"up_bps"`
	DownBPS uint64 `json:"down_bps"`
}

type OutboundTrafficSample struct {
	ObservationID string         `json:"observation_id"`
	Sequence      uint64         `json:"sequence"`
	Unavailable   bool           `json:"unavailable,omitempty"`
	Edges         []OutboundEdge `json:"edges"`
}

type OutboundDelayResult struct {
	Name    string  `json:"name"`
	DelayMS *int    `json:"delay_ms"`
	Error   *string `json:"error"`
}

type OutboundDelayReport struct {
	RequestID   string                `json:"request_id"`
	Unavailable bool                  `json:"unavailable,omitempty"`
	Results     []OutboundDelayResult `json:"results"`
}

type ControlCanvasProgress struct {
	ObservationID string                 `json:"observation_id,omitempty"`
	Deadline      int64                  `json:"deadline,omitempty"`
	DelayID       string                 `json:"delay_id,omitempty"`
	Traffic       *OutboundTrafficSample `json:"traffic,omitempty"`
	Delay         *OutboundDelayReport   `json:"delay,omitempty"`
}

type OutboundObservation struct {
	ID       string `json:"id"`
	Deadline int64  `json:"deadline"`
}

type OutboundDelayTask struct {
	ID       string   `json:"id"`
	Deadline int64    `json:"deadline"`
	Names    []string `json:"names"`
}

type ControlCanvasCommand struct {
	ServerTime  int64                `json:"server_time"`
	ReceivedAt  int64                `json:"received_at"`
	Observation *OutboundObservation `json:"observation,omitempty"`
	Delay       *OutboundDelayTask   `json:"delay,omitempty"`
}

// A legacy response is still a bare selector job.
type ControlClaimResponse struct {
	Job    *Job
	Canvas *ControlCanvasCommand
}

type canvasCommandEnvelope struct {
	Canvas *ControlCanvasCommand `json:"canvas"`
}

func (r ControlClaimResponse) MarshalJSON() ([]byte, error) {
	if r.Job != nil {
		return json.Marshal(r.Job)
	}
	return json.Marshal(canvasCommandEnvelope{Canvas: r.Canvas})
}

func (r *ControlClaimResponse) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if _, ok := fields["canvas"]; ok {
		var wire canvasCommandEnvelope
		if err := decodeStrict(data, &wire); err != nil {
			return err
		}
		if wire.Canvas == nil {
			return errors.New("missing canvas command")
		}
		*r = ControlClaimResponse{Canvas: wire.Canvas}
		return nil
	}
	var job Job
	if err := json.Unmarshal(data, &job); err != nil {
		return err
	}
	*r = ControlClaimResponse{Job: &job}
	return nil
}

func ValidOutboundDelayNames(names []string) bool {
	if len(names) == 0 || len(names) > MaxOutboundDelayNames {
		return false
	}
	for _, name := range names {
		if name == "" {
			return false
		}
	}
	return true
}

func (p ControlCanvasProgress) validate() error {
	if p.Traffic != nil {
		s := p.Traffic
		if s.ObservationID != p.ObservationID || !validID(s.ObservationID, 128) || s.Sequence == 0 || len(s.Edges) > MaxOutboundEdges || (s.Unavailable && len(s.Edges) != 0) {
			return errors.New("invalid traffic sample")
		}
		for _, edge := range s.Edges {
			if edge.From == "" || edge.To == "" || edge.From == edge.To {
				return errors.New("invalid traffic edge")
			}
		}
	}
	if p.Delay != nil {
		d := p.Delay
		if !validID(d.RequestID, 128) || d.RequestID != p.DelayID || len(d.Results) > MaxOutboundDelayNames || (d.Unavailable && len(d.Results) != 0) {
			return errors.New("invalid delay report")
		}
		for _, result := range d.Results {
			if (result.DelayMS == nil) == (result.Error == nil) ||
				(result.DelayMS != nil && (*result.DelayMS < 0 || *result.DelayMS > MaxOutboundDelayMillis)) ||
				(result.Error != nil && *result.Error != "timeout" && *result.Error != "failed") {
				return errors.New("invalid delay result")
			}
		}
	}
	return nil
}
