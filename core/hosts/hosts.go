// Package hosts 定义主机和跳板机链路。主机作为记录存放在加密保险库里（见 core/vault）。
package hosts

import (
	"net"
	"strconv"
)

// Host 是一台可连接的主机。整条记录（包括密码）加密后存进保险库。
type Host struct {
	// ID 在保险库内唯一，也是生成斑纹的种子，所以改名、改地址不会改变主机的样子。
	ID      string `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	// Auth 是认证方式，见 AuthAuto 等常量。
	Auth string `json:"auth,omitempty"`
	// KeyID 引用保险库里的一把私钥（见 core/keys）。
	KeyID string `json:"keyId,omitempty"`
	// Password 是保存的登录密码，为空时需要密码就询问。
	Password string `json:"password,omitempty"`
	Group    string `json:"group,omitempty"`
	// Production 为 true 的主机会有明显的危险标记。
	Production bool `json:"production,omitempty"`
	// ProxyJump 是逗号分隔的跳板机列表（OpenSSH 的写法），每项是另一台主机的名称，
	// 或者 [user@]host[:port]。见 ResolveRoute。
	ProxyJump string `json:"proxyJump,omitempty"`
	// ProxyID 引用保险库里的一条代理配置（见 Proxy）。
	ProxyID string `json:"proxyId,omitempty"`
	// Proxy 是直接填写的代理地址（兼容旧记录），例如 socks5://127.0.0.1:1080。
	Proxy string `json:"proxy,omitempty"`
	// ForwardAgent 为 true 时，连接这台主机后把本机 ssh-agent 转发给它。
	// 默认关闭：转发后，这台机器上的程序可以用本机钥匙再登录其他服务器。
	ForwardAgent bool `json:"forwardAgent,omitempty"`
	// TOTPSecret 是验证码密钥（Base32）。Digits、Period、Algorithm 为零值时用 6 位、30 秒、SHA1。
	TOTPSecret    string `json:"totpSecret,omitempty"`
	TOTPDigits    int    `json:"totpDigits,omitempty"`
	TOTPPeriod    int    `json:"totpPeriod,omitempty"`
	TOTPAlgorithm string `json:"totpAlgorithm,omitempty"`
	// SortOrder 是侧栏手动拖动排序权重，默认 0 表示未手动排序（按名称字母排）。
	SortOrder int `json:"sortOrder,omitempty"`
	// Distro 是操作系统或发行版标识（如 ubuntu, debian, alpine, macos, windows 等）。
	Distro string `json:"distro,omitempty"`
	// Protocol 是连接协议："ssh"（默认）、"telnet"、"serial"。
	Protocol string `json:"protocol,omitempty"`
	// BaudRate 是串口波特率（Protocol 为 "serial" 时生效），默认 115200。
	BaudRate int `json:"baudRate,omitempty"`
	// DataBits 是串口数据位（5/6/7/8），默认 8。
	DataBits int `json:"dataBits,omitempty"`
	// Parity 是串口校验位（"N"/"O"/"E"），默认 "N"。
	Parity string `json:"parity,omitempty"`
	// StopBits 是串口停止位（1/2），默认 1。
	StopBits int `json:"stopBits,omitempty"`
	// Tags 是主机的分类标签列表，用于侧栏筛选。
	Tags []string `json:"tags,omitempty"`
	// LogonScript 是会话建立后自动发送到远端终端的初始化脚本（多行文本）。
	LogonScript string `json:"logonScript,omitempty"`
	// Bookmarks 是 SFTP 文件抽屉为这台主机收藏的常用远程目录路径。
	Bookmarks []string `json:"bookmarks,omitempty"`
	// AINote 是用户为这台主机编写的 AI 运维备注（环境角色、关键路径、禁止操作等）。
	AINote string `json:"aiNote,omitempty"`
	// AIPolicy 控制 AI 对这台主机的访问策略：""（默认）、"readonly"、"disabled"、"local_only"。
	AIPolicy string `json:"aiPolicy,omitempty"`
}

// 主机级 AI 访问策略常量。
const (
	AIPolicyDefault   = ""
	AIPolicyReadOnly  = "readonly"
	AIPolicyDisabled  = "disabled"
	AIPolicyLocalOnly = "local_only"
)

// 支持的连接协议常量
const (
	ProtocolSSH    = "ssh"
	ProtocolTelnet = "telnet"
	ProtocolSerial = "serial"
)

// EffectiveProtocol 返回有效连接协议，默认为 "ssh"。
func (h *Host) EffectiveProtocol() string {
	if h.Protocol == "" {
		return ProtocolSSH
	}
	return h.Protocol
}

// EffectiveBaudRate 返回有效串口波特率，默认为 115200。
func (h *Host) EffectiveBaudRate() int {
	if h.BaudRate <= 0 {
		return 115200
	}
	return h.BaudRate
}

// EffectiveDataBits 返回有效串口数据位，默认为 8。
func (h *Host) EffectiveDataBits() int {
	if h.DataBits >= 5 && h.DataBits <= 8 {
		return h.DataBits
	}
	return 8
}

// EffectiveParity 返回有效串口校验位，默认为 "N"。
func (h *Host) EffectiveParity() string {
	switch h.Parity {
	case "O", "E":
		return h.Parity
	default:
		return "N"
	}
}

// EffectiveStopBits 返回有效串口停止位，默认为 1。
func (h *Host) EffectiveStopBits() int {
	if h.StopBits == 2 {
		return 2
	}
	return 1
}

// Proxy 是一条独立管理的代理配置，供多台主机复用，整条记录（包括密码）加密存进保险库。
type Proxy struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind,omitempty"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	User    string `json:"user,omitempty"`
	// Password 是代理认证密码，属于秘密。
	Password string `json:"password,omitempty"`
}

// 代理协议类型。
const (
	ProxySOCKS5 = "socks5"
	ProxyHTTP   = "http"
)

// Label 返回界面展示的协议名称。
func (p Proxy) Label() string {
	if p.Kind == ProxyHTTP {
		return "HTTP"
	}
	return "SOCKS5"
}

// Target 返回 kind://[user@]host:port 形式的地址（不含密码），用于界面和日志展示。
func (p Proxy) Target() string {
	kind := p.Kind
	if kind == "" {
		kind = ProxySOCKS5
	}
	addr := p.Address
	if p.Port > 0 {
		addr = net.JoinHostPort(p.Address, strconv.Itoa(p.Port))
	}
	if p.User != "" {
		return kind + "://" + p.User + "@" + addr
	}
	return kind + "://" + addr
}

// 认证方式。
const (
	// AuthAuto 依次尝试选定的私钥（如果有）、ssh-agent，都不行再询问密码。和 OpenSSH 的默认行为一致。
	AuthAuto = ""
	// AuthPassword 只用密码登录，不碰 agent 和私钥：agent 里钥匙多时，
	// 服务器可能在轮到密码之前就因为失败次数过多断开连接。
	AuthPassword = "password"
	// AuthKey 只用选定的私钥登录。
	AuthKey = "key"
)

// Target 返回 user@host 形式的文字，端口不是 22 时带上端口。
func (h Host) Target() string {
	hostPart := h.Address
	if h.Port != 0 && h.Port != 22 {
		hostPart = net.JoinHostPort(h.Address, strconv.Itoa(h.Port))
	}
	if h.User != "" {
		return h.User + "@" + hostPart
	}
	return hostPart
}
