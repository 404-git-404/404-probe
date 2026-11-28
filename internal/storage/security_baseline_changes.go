package storage

import "404-probe/internal/protocol"

type SecurityChange struct {
	Kind   string `json:"kind"`
	Change string `json:"change"`
	Item   any    `json:"item"`
}

func SecurityChanges(baseline, current *protocol.SecuritySnapshot) []SecurityChange {
	changes := []SecurityChange{}
	sshIdentity := func(item protocol.SecuritySSHKey) [2]string { return [2]string{item.User, item.Fingerprint} }
	type portKey struct {
		Protocol string
		Port     uint16
	}
	portIdentity := func(item protocol.SecurityPort) portKey { return portKey{item.Protocol, item.Port} }
	appendSecurityChanges(&changes, "ssh_key", baseline.SSHKeys, current.SSHKeys, sshIdentity, true, nil)
	appendSecurityChanges(&changes, "port", baseline.Ports, current.Ports, portIdentity, false, nil)
	appendSecurityChanges(&changes, "uid0", baseline.UID0, current.UID0, func(item string) string { return item }, false, nil)
	appendSecurityChanges(&changes, "sudo_member", baseline.SudoMembers, current.SudoMembers,
		func(item protocol.SecuritySudoMember) protocol.SecuritySudoMember { return item }, false, nil)
	appendSecurityChanges(&changes, "sudoers_file", baseline.SudoersFiles, current.SudoersFiles,
		func(item protocol.SecuritySudoersFile) string { return item.Path }, true,
		func(a, b protocol.SecuritySudoersFile) bool { return a.SHA256 != b.SHA256 })
	return changes
}

func appendSecurityChanges[T any, K comparable](changes *[]SecurityChange, kind string, baseline, current []T,
	identity func(T) K, reportRemoved bool, modified func(T, T) bool) {
	before := make(map[K]T, len(baseline))
	for _, item := range baseline {
		before[identity(item)] = item
	}
	after := make(map[K]bool, len(current))
	for _, item := range current {
		key := identity(item)
		old, exists := before[key]
		if !after[key] {
			if !exists {
				*changes = append(*changes, SecurityChange{kind, "added", item})
			} else if modified != nil && modified(old, item) {
				*changes = append(*changes, SecurityChange{kind, "modified", item})
			}
		}
		after[key] = true
	}
	if reportRemoved {
		for _, item := range baseline {
			if key := identity(item); !after[key] {
				*changes = append(*changes, SecurityChange{kind, "removed", item})
				after[key] = true
			}
		}
	}
}
