package collector

import (
	"os"
	"runtime"
	"strings"
	"unicode/utf8"

	"404-probe/internal/hosthealth"
	"404-probe/internal/protocol"
)

func ReadHardware(cores uint32) protocol.HardwareInfo {
	info := protocol.HardwareInfo{CPUCores: cores, Container: hosthealth.InContainer()}
	if runtime.GOOS != "linux" {
		return info
	}
	raw, _ := os.ReadFile("/proc/cpuinfo")
	info.CPUModel, info.CPUFlags = cpuHardware(string(raw), runtime.GOARCH)
	info.Vendor = readHardwareText("/sys/class/dmi/id/sys_vendor")
	info.Product = readHardwareText("/sys/class/dmi/id/product_name")
	return info
}

var armCPUModels = map[string]string{
	"0x41 0xd0c": "Arm Neoverse N1",
	"0x41 0xd40": "Arm Neoverse V1",
	"0x41 0xd49": "Arm Neoverse N2",
	"0x41 0xd4f": "Arm Neoverse V2",
	"0x41 0xd84": "Arm Neoverse V3",
	"0x41 0xd8e": "Arm Neoverse N3",
	"0xc0 0xac3": "Ampere AmpereOne",
	"0xc0 0xac4": "Ampere AmpereOne M",
}

func cpuHardware(cpuinfo, arch string) (string, []string) {
	fields := make(map[string]string)
	for line := range strings.SplitSeq(cpuinfo, "\n") {
		key, value, ok := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		if ok && fields[key] == "" {
			fields[key] = strings.TrimSpace(value)
		}
	}
	var model string
	var allowed []string
	var flags string
	switch arch {
	case "386", "amd64":
		model, flags = fields["model name"], fields["flags"]
		allowed = []string{"aes", "avx2", "avx512f"}
	case "arm64":
		code := strings.ToLower(strings.TrimSpace(fields["CPU implementer"] + " " + fields["CPU part"]))
		model = armCPUModels[code]
		if model == "" {
			model = code
		}
		flags = fields["Features"]
		allowed = []string{"aes", "sha2"}
	}
	var selected []string
	for _, allowed := range allowed {
		for flag := range strings.FieldsSeq(flags) {
			if allowed == flag {
				selected = append(selected, flag)
				break
			}
		}
	}
	return hardwareText(model), selected
}

func readHardwareText(path string) string {
	data, _ := os.ReadFile(path)
	return hardwareText(string(data))
}

func hardwareText(value string) string {
	value = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(value, "\x00", ""), ""))
	if len(value) > 128 {
		value = value[:128]
		for !utf8.ValidString(value) {
			value = value[:len(value)-1]
		}
	}
	return value
}
