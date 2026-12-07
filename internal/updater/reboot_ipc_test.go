package updater

import "testing"

func TestRebootRequestTakesNoParameters(t *testing.T) {
	valid := Request{ProtocolVersion: 1, Action: ActionReboot}
	if err := valid.Validate(); err != nil {
		t.Fatalf("plain reboot request: %v", err)
	}
	for name, request := range map[string]Request{
		"protocol 2":     {ProtocolVersion: 2, Action: ActionReboot},
		"operation":      {ProtocolVersion: 1, Action: ActionReboot, OperationID: "0123456789abcdef0123456789abcdef"},
		"target version": {ProtocolVersion: 1, Action: ActionReboot, TargetVersion: "v1.8.1"},
		"receipt":        {ProtocolVersion: 1, Action: ActionReboot, ReceiptToken: "x"},
		"channel":        {ProtocolVersion: 1, Action: ActionReboot, Channel: "stable"},
		"commit":         {ProtocolVersion: 1, Action: ActionReboot, TargetCommit: "abc"},
		"nonce":          {ProtocolVersion: 1, Action: ActionReboot, Nonce: "0123456789abcdef0123456789abcdef"},
	} {
		if request.Validate() == nil {
			t.Errorf("%s: reboot request with parameters was accepted", name)
		}
	}
}
