package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	// TrafficOfferHeader distinguishes the first report from a v1.8.4 report.
	// Old Servers ignore it and still receive the legacy format.
	TrafficOfferHeader = "X-404-Probe-Traffic-V185"
	KnownRevsHeader    = "X-404-Probe-Known-Revs"
	FeaturesHeader     = "X-404-Probe-Features"
	ClaimTypesHeader   = "X-404-Probe-Claim-Types"
	UpgradeClaimHeader = "X-404-Probe-Upgrade-Claim"
)

type ReportPending struct {
	Jobs          bool `json:"jobs,omitempty"`
	Upgrade       bool `json:"upgrade,omitempty"`
	Removal       bool `json:"removal,omitempty"`
	CountryLookup bool `json:"country_lookup,omitempty"`
}

type ReportRevs struct {
	Caps    string `json:"caps,omitempty"`
	Quality string `json:"quality,omitempty"`
	Checks  string `json:"checks,omitempty"`
}

func (r ReportRevs) Header() string {
	var parts []string
	for _, pair := range [...]struct{ key, value string }{{"caps", r.Caps}, {"quality", r.Quality}, {"checks", r.Checks}} {
		if pair.value != "" {
			parts = append(parts, pair.key+"="+pair.value)
		}
	}
	return strings.Join(parts, ",")
}

func ParseKnownRevs(header string) (r ReportRevs) {
	for entry := range strings.SplitSeq(header, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok || len(value) != 16 || strings.ToLower(value) != value {
			continue
		}
		if _, err := hex.DecodeString(value); err != nil {
			continue
		}
		switch key {
		case "caps":
			r.Caps = value
		case "quality":
			r.Quality = value
		case "checks":
			r.Checks = value
		}
	}
	return r
}

// ReportBlockRev fingerprints the block's standard JSON representation.
func ReportBlockRev(block any) string {
	wire, err := json.Marshal(block)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(wire)
	return hex.EncodeToString(sum[:8])
}

var reportFeatures = [...]struct{ short, name, value string }{
	{"tcp", QualityTCPLossHeader, QualityTCPLossSemantics},
	{"sys", SystemCheckHeader, "1"},
	{"q2", QualityVersionHeader, "2"},
	{"stage", QualitySemanticsHeader, QualityStagedSemantics},
	{"targets", QualityTargetsHeader, QualityTargetsUserV1},
	{"obj", QualityObjectsHeader, "1"},
	{"ot", OutboundTrafficHeader, "1"},
	{"od", OutboundDelayHeader, "1"},
}

func PackFeatures(h http.Header) {
	var features []string
	for _, f := range reportFeatures {
		if values := h.Values(f.name); len(values) == 1 && values[0] == f.value {
			features = append(features, f.short)
			h.Del(f.name)
		}
	}
	if len(features) > 0 {
		h.Set(FeaturesHeader, strings.Join(features, ","))
	}
}

func ExpandFeatures(h http.Header) {
	for _, value := range h.Values(FeaturesHeader) {
		for short := range strings.SplitSeq(value, ",") {
			short = strings.TrimSpace(short)
			for _, f := range reportFeatures {
				if _, exists := h[http.CanonicalHeaderKey(f.name)]; short == f.short && !exists {
					h.Set(f.name, f.value)
					break
				}
			}
		}
	}
}
