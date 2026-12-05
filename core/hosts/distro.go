package hosts

import (
	"bufio"
	"strings"
)

// 发行版与操作系统标识常量。
const (
	DistroAuto     = ""
	DistroUbuntu   = "ubuntu"
	DistroDebian   = "debian"
	DistroCentOS   = "centos"
	DistroRedHat   = "redhat"
	DistroFedora   = "fedora"
	DistroArch     = "arch"
	DistroAlpine   = "alpine"
	DistroRocky    = "rocky"
	DistroAlma     = "alma"
	DistroOpenSUSE = "opensuse"
	DistroMacOS    = "macos"
	DistroFreeBSD  = "freebsd"
	DistroOpenBSD  = "openbsd"
	DistroWindows  = "windows"
	DistroLinux    = "linux"
)

// DistroOption 是供界面下拉框选择的主机系统项。
type DistroOption struct {
	Key   string
	Label string
}

type distroEntry struct {
	key     string
	label   string
	aliases []string
	matches []string
}

var distroCatalog = []distroEntry{
	{key: DistroUbuntu, label: "Ubuntu", aliases: []string{"ubuntu"}, matches: []string{"ubuntu"}},
	{key: DistroDebian, label: "Debian", aliases: []string{"debian"}, matches: []string{"debian"}},
	{key: DistroCentOS, label: "CentOS", aliases: []string{"centos"}, matches: []string{"centos"}},
	{key: DistroRedHat, label: "Red Hat (RHEL)", aliases: []string{"rhel", "redhat", "red hat"}, matches: []string{"red hat", "rhel"}},
	{key: DistroRocky, label: "Rocky Linux", aliases: []string{"rocky", "rocky linux"}, matches: []string{"rocky"}},
	{key: DistroAlma, label: "AlmaLinux", aliases: []string{"alma", "almalinux", "alma linux"}, matches: []string{"alma"}},
	{key: DistroFedora, label: "Fedora", aliases: []string{"fedora"}, matches: []string{"fedora"}},
	{key: DistroArch, label: "Arch Linux", aliases: []string{"arch", "archlinux", "arch linux", "manjaro"}, matches: []string{"arch linux", "archlinux", "manjaro"}},
	{key: DistroAlpine, label: "Alpine Linux", aliases: []string{"alpine", "alpinelinux"}, matches: []string{"alpine"}},
	{key: DistroOpenSUSE, label: "openSUSE", aliases: []string{"opensuse", "suse", "opensuse-leap", "opensuse-tumbleweed"}, matches: []string{"suse"}},
	{key: DistroMacOS, label: "macOS", aliases: []string{"macos", "darwin", "mac", "os x", "apple"}},
	{key: DistroFreeBSD, label: "FreeBSD", aliases: []string{"freebsd"}},
	{key: DistroOpenBSD, label: "OpenBSD", aliases: []string{"openbsd"}},
	{key: DistroWindows, label: "Windows", aliases: []string{"windows", "win", "cygwin", "mingw", "msys"}},
	{key: DistroLinux, label: "通用 Linux", aliases: []string{"linux", "gnu/linux"}},
}

// SupportedDistros 返回界面支持手动选择的发行版列表。
func SupportedDistros() []DistroOption {
	out := make([]DistroOption, 0, len(distroCatalog)+1)
	out = append(out, DistroOption{Key: DistroAuto, Label: "自动识别"})
	for _, d := range distroCatalog {
		out = append(out, DistroOption{Key: d.key, Label: d.label})
	}
	return out
}

// NormalizeDistro 将输入字符串标准化为受支持的 Distro 标识；无法识别时返回空串。
func NormalizeDistro(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	for _, d := range distroCatalog {
		for _, a := range d.aliases {
			if s == a {
				return d.key
			}
		}
	}
	return ""
}

// DetectDistro 解析远端命令探针结果（通常来自 /etc/os-release 或 uname -s）。
func DetectDistro(osReleaseContent, unameOutput string) string {
	if osReleaseContent != "" {
		fields := parseOSRelease(osReleaseContent)
		id := strings.ToLower(fields["id"])
		if norm := NormalizeDistro(id); norm != "" {
			return norm
		}
		// 检查 ID_LIKE（如 rocky/alma 会写 ID_LIKE="rhel centos fedora"）
		for _, part := range strings.Fields(strings.ToLower(fields["id_like"])) {
			if norm := NormalizeDistro(part); norm != "" {
				return norm
			}
		}
		name := strings.ToLower(fields["name"] + " " + fields["pretty_name"])
		for _, d := range distroCatalog {
			for _, m := range d.matches {
				if strings.Contains(name, m) {
					return d.key
				}
			}
		}
		// 避免 "aarch64" 误命中 "arch"，仅当出现独立词 "arch" 时才判定为 Arch Linux。
		for _, tok := range strings.Fields(name) {
			if tok == "arch" {
				return DistroArch
			}
		}
	}

	u := strings.TrimSpace(unameOutput)
	switch {
	case strings.EqualFold(u, "Darwin"):
		return DistroMacOS
	case strings.EqualFold(u, "FreeBSD"):
		return DistroFreeBSD
	case strings.EqualFold(u, "OpenBSD"):
		return DistroOpenBSD
	case strings.HasPrefix(strings.ToLower(u), "cygwin") ||
		strings.HasPrefix(strings.ToLower(u), "mingw") ||
		strings.HasPrefix(strings.ToLower(u), "msys"):
		return DistroWindows
	case strings.EqualFold(u, "Linux"):
		return DistroLinux
	}

	return ""
}

func parseOSRelease(content string) map[string]string {
	res := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		res[strings.ToLower(k)] = v
	}
	return res
}
