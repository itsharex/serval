// Package serial 实现跨平台串口通信（Serial Port / RS-232 / UART）。
// 支持常见波特率（9600、19200、38400、57600、115200 等）、数据位、停止位和奇偶校验。
// 不依赖 UI。
package serial

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	gserial "go.bug.st/serial"
)

var (
	// ErrUnsupportedBaudRate 表示指定的波特率不受底层系统支持。
	ErrUnsupportedBaudRate = errors.New("不支持的波特率")
	// ErrInvalidConfig 表示串口参数无效。
	ErrInvalidConfig = errors.New("无效的串口配置")
	// ErrPermission 表示没有权限打开串口设备。
	ErrPermission = errors.New("没有权限打开串口设备")
	// ErrNotFound 表示串口设备不存在。
	ErrNotFound = errors.New("串口设备不存在")
	// ErrBusy 表示串口设备已被其他程序占用。
	ErrBusy = errors.New("串口设备正被占用")
)

// Parity 奇偶校验类型
type Parity string

const (
	ParityNone  Parity = "N" // 无校验
	ParityOdd   Parity = "O" // 奇校验
	ParityEven  Parity = "E" // 偶校验
	ParityMark  Parity = "M" // 标记校验
	ParitySpace Parity = "S" // 空格校验
)

// StopBits 停止位数
type StopBits int

const (
	StopBits1   StopBits = 1
	StopBits1_5 StopBits = 15 // 1.5 停止位
	StopBits2   StopBits = 2
)

// Config 串口配置参数
type Config struct {
	Name     string   // 串口设备路径，例如 /dev/ttyUSB0 或 COM3
	BaudRate int      // 波特率，默认 115200
	DataBits int      // 数据位：5, 6, 7, 8，默认 8
	Parity   Parity   // 奇偶校验，默认 ParityNone
	StopBits StopBits // 停止位，默认 StopBits1
}

// DefaultConfig 返回常用默认串口配置。
func DefaultConfig(name string) Config {
	return Config{
		Name:     name,
		BaudRate: 115200,
		DataBits: 8,
		Parity:   ParityNone,
		StopBits: StopBits1,
	}
}

// Port 表示已打开的串口连接，实现 io.ReadWriteCloser 和 Resize 方法以接入终端。
type Port struct {
	rwc io.ReadWriteCloser
}

// NewPort 用现有的 ReadWriteCloser 创建 Port（方便测试与自定义流）。
func NewPort(rwc io.ReadWriteCloser) *Port {
	return &Port{rwc: rwc}
}

func (p *Port) Read(b []byte) (int, error) {
	return p.rwc.Read(b)
}

func (p *Port) Write(b []byte) (int, error) {
	return p.rwc.Write(b)
}

func (p *Port) Close() error {
	return p.rwc.Close()
}

// Resize 实现 shellConn 接口。串口为物理字符流，无需窗口重置协议。
func (p *Port) Resize(cols, rows int) error {
	return nil
}

// Open 按给定参数打开本地串口设备，底层由 go.bug.st/serial 跨平台实现（纯 Go，无需 CGO）。
func Open(cfg Config) (*Port, error) {
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: 串口名称不能为空", ErrInvalidConfig)
	}
	if cfg.BaudRate == 0 {
		cfg.BaudRate = 115200
	}
	if cfg.BaudRate < 0 {
		return nil, ErrUnsupportedBaudRate
	}
	if cfg.DataBits == 0 {
		cfg.DataBits = 8
	}
	if cfg.DataBits < 5 || cfg.DataBits > 8 {
		return nil, fmt.Errorf("%w: 数据位必须为 5~8", ErrInvalidConfig)
	}

	var parity gserial.Parity
	switch cfg.Parity {
	case "", ParityNone:
		parity = gserial.NoParity
	case ParityOdd:
		parity = gserial.OddParity
	case ParityEven:
		parity = gserial.EvenParity
	case ParityMark:
		parity = gserial.MarkParity
	case ParitySpace:
		parity = gserial.SpaceParity
	default:
		return nil, fmt.Errorf("%w: 不支持的校验位 %q", ErrInvalidConfig, cfg.Parity)
	}

	var stopBits gserial.StopBits
	switch cfg.StopBits {
	case 0, StopBits1:
		stopBits = gserial.OneStopBit
	case StopBits1_5:
		stopBits = gserial.OnePointFiveStopBits
	case StopBits2:
		stopBits = gserial.TwoStopBits
	default:
		return nil, fmt.Errorf("%w: 不支持的停止位 %d", ErrInvalidConfig, cfg.StopBits)
	}

	port, err := gserial.Open(name, &gserial.Mode{
		BaudRate: cfg.BaudRate,
		DataBits: cfg.DataBits,
		Parity:   parity,
		StopBits: stopBits,
	})
	if err != nil {
		return nil, mapSerialError(err)
	}
	return &Port{rwc: port}, nil
}

// ListPorts 枚举当前系统可用串口，按自然序排序返回。
func ListPorts() []string {
	ports, err := gserial.GetPortsList()
	if err != nil || len(ports) == 0 {
		return nil
	}
	sortPortNames(ports)
	return ports
}

func sortPortNames(ports []string) {
	sort.Slice(ports, func(i, j int) bool {
		ni, okI := parseCOMNumber(ports[i])
		nj, okJ := parseCOMNumber(ports[j])
		if okI && okJ && ni != nj {
			return ni < nj
		}
		return ports[i] < ports[j]
	})
}

func parseCOMNumber(name string) (int, bool) {
	up := strings.ToUpper(strings.TrimSpace(name))
	if !strings.HasPrefix(up, "COM") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(up, "COM"))
	if err != nil {
		return 0, false
	}
	return n, true
}

func mapSerialError(err error) error {
	var pe *gserial.PortError
	if errors.As(err, &pe) {
		switch pe.Code() {
		case gserial.PortNotFound:
			return fmt.Errorf("%w: %v", ErrNotFound, err)
		case gserial.PermissionDenied:
			return fmt.Errorf("%w: %v", ErrPermission, err)
		case gserial.PortBusy:
			return fmt.Errorf("%w: %v", ErrBusy, err)
		case gserial.InvalidSpeed:
			return fmt.Errorf("%w: %v", ErrUnsupportedBaudRate, err)
		case gserial.InvalidDataBits, gserial.InvalidParity, gserial.InvalidStopBits, gserial.InvalidSerialPort:
			return fmt.Errorf("%w: %v", ErrInvalidConfig, err)
		}
	}
	return err
}
