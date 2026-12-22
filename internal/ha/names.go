package ha

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
)

// A node id is the name the user typed plus a random part, so that a machine
// that reuses a name is still a different node.
var nodeSuffix = regexp.MustCompile(`-[0-9a-f]{8}$`)

const nodeNameLimit = 63 - 9

// NewNodeID is used by ha init and ha join.
func NewNodeID(name string) (string, error) {
	if len(name) > nodeNameLimit || !nodeName.MatchString(name) {
		return "", errors.New("名称只能用字母、数字、下划线和短横线，以字母或数字开头，最长 54 个字符")
	}
	var random [4]byte
	_, _ = rand.Read(random[:])
	return name + "-" + hex.EncodeToString(random[:]), nil
}

// ShortName is the part of a node id that the user typed.
func ShortName(id string) string { return nodeSuffix.ReplaceAllString(id, "") }

// displayName shows the typed name, or the full id when both nodes of the pair
// were given the same one.
func displayName(id string, l Lease) string {
	short := ShortName(id)
	for _, other := range []string{l.Holder, l.Standby} {
		if other != "" && other != id && ShortName(other) == short {
			return id
		}
	}
	return short
}
