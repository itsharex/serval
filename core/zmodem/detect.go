package zmodem

import "bytes"

// Kind 是终端里出现的 ZMODEM 请求。
type Kind int

const (
	// Download：远程运行了 sz，要把文件发过来。
	Download Kind = iota + 1
	// Upload：远程运行了 rz，等着接收文件。
	Upload
)

// 远程 sz 一开始发 ZRQINIT 的十六进制帧头，远程 rz 一开始发 ZRINIT 的十六进制帧头。
// 两者共享 5 字节前缀 "**\x18B0"。
var (
	sigPrefix   = []byte{zpad, zpad, zdle, zhex, '0'}
	sigDownload = []byte{zpad, zpad, zdle, zhex, '0', '0'}
	sigUpload   = []byte{zpad, zpad, zdle, zhex, '0', '1'}
)

// Detector 在终端输出里找 ZMODEM 的起始信号。信号可能被拆在两次读取之间，所以保留上一段的末尾。
type Detector struct {
	tail [5]byte
	n    int
}

// Scan 检查新到的一段输出 chunk（正常输出路径零堆分配）。
//
// 没找到时返回 kind 为 0，整段都应该显示到终端。找到时，chunk[:show] 是信号之前、应该显示的部分，
// session 是从信号开始的数据（可能包含上一段末尾的几个字节），交给会话作为开头。
func (d *Detector) Scan(chunk []byte) (kind Kind, show int, session []byte) {
	if len(chunk) == 0 {
		return 0, 0, nil
	}

	// 1. 先检查跨分段边界的情况（最多需要 tail[n] + chunk[:min(5, len(chunk))]，全在栈上完成）。
	if d.n > 0 {
		var bridge [10]byte
		copy(bridge[:d.n], d.tail[:d.n])
		take := min(5, len(chunk))
		copy(bridge[d.n:d.n+take], chunk[:take])
		bSlice := bridge[:d.n+take]

		if k, off := findSignal(bSlice); k != 0 && off < d.n {
			tailPrefixLen := d.n - off
			session = make([]byte, tailPrefixLen+len(chunk))
			copy(session[:tailPrefixLen], d.tail[off:d.n])
			copy(session[tailPrefixLen:], chunk)
			d.n = 0
			return k, 0, session
		}
	}

	// 2. 在当前 chunk 内单遍扫描 5 字节公共前缀。
	if k, idx := findSignal(chunk); k != 0 {
		d.n = 0
		return k, idx, chunk[idx:]
	}

	// 3. 未命中：更新最多 5 字节的尾部窗口。
	if len(chunk) >= 5 {
		copy(d.tail[:], chunk[len(chunk)-5:])
		d.n = 5
	} else {
		var combined [10]byte
		copy(combined[:d.n], d.tail[:d.n])
		copy(combined[d.n:], chunk)
		total := d.n + len(chunk)
		keep := min(5, total)
		copy(d.tail[:keep], combined[total-keep:total])
		d.n = keep
	}
	return 0, len(chunk), nil
}

func findSignal(b []byte) (Kind, int) {
	for start := 0; start+6 <= len(b); {
		i := bytes.Index(b[start:], sigPrefix)
		if i < 0 {
			return 0, -1
		}
		pos := start + i
		if pos+6 > len(b) {
			return 0, -1
		}
		switch b[pos+5] {
		case '0':
			return Download, pos
		case '1':
			return Upload, pos
		}
		start = pos + 1
	}
	return 0, -1
}

// Reset 清掉保留的末尾，会话结束后调用。
func (d *Detector) Reset() { d.n = 0 }
