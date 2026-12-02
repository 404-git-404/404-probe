package protocol

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	MaxOutboundSnapshotBytes    = 256 << 10
	LegacyOutboundSnapshotBytes = 64 << 10
	MaxOutboundSelectors        = 64
	MaxOutboundChoices          = 256
	MaxOutboundNameBytes        = 256
	MaxOutboundNodes            = 512
	MaxOutboundTypeBytes        = 32
	MaxOutboundDelayMillis      = 600000
	OutboundGraphTooMany        = "too_many"
)

type OutboundStatus string

const (
	OutboundStatusConnected    OutboundStatus = "connected"
	OutboundStatusNotDetected  OutboundStatus = "not_detected"
	OutboundStatusAuthRequired OutboundStatus = "auth_required"
	OutboundStatusUnavailable  OutboundStatus = "unavailable"
)

type OutboundSelector struct {
	Name    string   `json:"name"`
	Current string   `json:"current"`
	Choices []string `json:"choices"`
}

type OutboundSnapshot struct {
	Available    bool               `json:"available"`
	Status       OutboundStatus     `json:"status,omitempty"`
	OrderSource  string             `json:"order_source,omitempty"`
	Selectors    []OutboundSelector `json:"selectors"`
	Graph        *OutboundGraph     `json:"graph,omitempty"`
	GraphOmitted string             `json:"graph_omitted,omitempty"`
}

type OutboundGraph struct {
	Nodes []OutboundNode `json:"nodes"`
}

type OutboundNode struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Current string   `json:"current,omitempty"`
	Choices []string `json:"choices,omitempty"`
	DelayMS *int     `json:"delay_ms,omitempty"`
}

func (n OutboundNode) IsGroup() bool {
	return n.Type == "selector" || n.Type == "urltest"
}

func (s OutboundSnapshot) Validate() error {
	if s.Status != "" && s.Status != OutboundStatusConnected && s.Status != OutboundStatusNotDetected && s.Status != OutboundStatusAuthRequired && s.Status != OutboundStatusUnavailable {
		return errors.New("outbound status is invalid")
	}
	if s.Available && s.Status != "" && s.Status != OutboundStatusConnected {
		return errors.New("available snapshot must have connected status")
	}
	if !s.Available && s.Status == OutboundStatusConnected {
		return errors.New("connected snapshot must be available")
	}
	if !s.Available && len(s.Selectors) != 0 {
		return errors.New("unavailable snapshot must not contain selectors")
	}
	if s.OrderSource != "" && s.OrderSource != "config" && s.OrderSource != "name" {
		return errors.New("outbound order source is invalid")
	}
	if !s.Available && s.OrderSource != "" {
		return errors.New("unavailable snapshot must not contain an order source")
	}
	if !s.Available && (s.Graph != nil || s.GraphOmitted != "") {
		return errors.New("unavailable snapshot must not contain graph information")
	}
	if s.GraphOmitted != "" {
		if s.GraphOmitted != OutboundGraphTooMany {
			return errors.New("outbound graph omission reason is invalid")
		}
		if s.Graph != nil {
			return errors.New("outbound graph and omission reason are mutually exclusive")
		}
	}
	if len(s.Selectors) > MaxOutboundSelectors {
		return fmt.Errorf("selectors must contain at most %d entries", MaxOutboundSelectors)
	}
	seen := make(map[string]struct{}, len(s.Selectors))
	for index, selector := range s.Selectors {
		if err := validateOutboundName(selector.Name); err != nil {
			return fmt.Errorf("selector %d name: %w", index, err)
		}
		if _, exists := seen[selector.Name]; exists {
			return fmt.Errorf("selector %d name is duplicated", index)
		}
		seen[selector.Name] = struct{}{}
		if err := validateOutboundName(selector.Current); err != nil {
			return fmt.Errorf("selector %d current: %w", index, err)
		}
		if len(selector.Choices) == 0 || len(selector.Choices) > MaxOutboundChoices {
			return fmt.Errorf("selector %d choices must contain between 1 and %d entries", index, MaxOutboundChoices)
		}
		choiceSeen := make(map[string]struct{}, len(selector.Choices))
		currentFound := false
		for choiceIndex, choice := range selector.Choices {
			if err := validateOutboundName(choice); err != nil {
				return fmt.Errorf("selector %d choice %d: %w", index, choiceIndex, err)
			}
			if _, exists := choiceSeen[choice]; exists {
				return fmt.Errorf("selector %d choice %d is duplicated", index, choiceIndex)
			}
			choiceSeen[choice] = struct{}{}
			currentFound = currentFound || choice == selector.Current
		}
		if !currentFound {
			return fmt.Errorf("selector %d current is not present in choices", index)
		}
	}
	if s.Graph != nil {
		return s.Graph.Validate()
	}
	return nil
}

func (g OutboundGraph) Validate() error {
	if len(g.Nodes) > MaxOutboundNodes {
		return fmt.Errorf("outbound graph must contain at most %d nodes", MaxOutboundNodes)
	}
	names := make(map[string]struct{}, len(g.Nodes))
	for i, node := range g.Nodes {
		if node.Name == "" {
			return fmt.Errorf("outbound node %d name is required", i)
		}
		if _, exists := names[node.Name]; exists {
			return fmt.Errorf("outbound node %d name is duplicated", i)
		}
		names[node.Name] = struct{}{}
		if !validOutboundType(node.Type) {
			return fmt.Errorf("outbound node %d type is invalid", i)
		}
		if node.DelayMS != nil && (*node.DelayMS < 0 || *node.DelayMS > MaxOutboundDelayMillis) {
			return fmt.Errorf("outbound node %d delay is out of range", i)
		}
	}
	for i, node := range g.Nodes {
		if !node.IsGroup() {
			if node.Current != "" || node.Choices != nil {
				return fmt.Errorf("outbound exit %d must not contain current or choices", i)
			}
			continue
		}
		if len(node.Choices) == 0 || len(node.Choices) > MaxOutboundChoices {
			return fmt.Errorf("outbound group %d choices must contain between 1 and %d entries", i, MaxOutboundChoices)
		}
		choices := make(map[string]struct{}, len(node.Choices))
		for j, choice := range node.Choices {
			if _, exists := choices[choice]; exists {
				return fmt.Errorf("outbound group %d choice %d is duplicated", i, j)
			}
			if _, exists := names[choice]; !exists {
				return fmt.Errorf("outbound group %d choice %d has no corresponding node", i, j)
			}
			choices[choice] = struct{}{}
		}
		if _, exists := choices[node.Current]; !exists {
			return fmt.Errorf("outbound group %d current is not present in choices", i)
		}
	}
	return nil
}

func validOutboundType(value string) bool {
	if len(value) == 0 || len(value) > MaxOutboundTypeBytes {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func validateOutboundName(value string) error {
	if strings.TrimSpace(value) != value || value == "" || !utf8.ValidString(value) || len(value) > MaxOutboundNameBytes {
		return fmt.Errorf("must be valid, non-blank UTF-8 with at most %d bytes", MaxOutboundNameBytes)
	}
	return nil
}
