package telnet

import (
	"bytes"
	"io"
	"net"
	"testing"
)

func FuzzTelnetFilter(f *testing.F) {
	f.Add([]byte("hello world\r\n"))
	f.Add([]byte{cmdIAC, cmdDO, optNAWS, cmdIAC, cmdSB, optTTYPE, 1, cmdIAC, cmdSE})
	f.Add([]byte{cmdIAC, cmdSB, optTTYPE, 'a', 'b', 'c'}) // unclosed SB
	f.Add([]byte{cmdIAC, cmdIAC, 'x', cmdIAC, cmdWILL, optEcho})
	// 超过 maxSBBuf 的未闭合子协商洪泛
	flood := append([]byte{cmdIAC, cmdSB, optTTYPE}, bytes.Repeat([]byte{'A'}, 8192)...)
	f.Add(flood)

	f.Fuzz(func(t *testing.T, data []byte) {
		runChunked := func(splitAt int) {
			c1, c2 := net.Pipe()
			conn := Wrap(c1)
			go func() {
				_, _ = io.Copy(io.Discard, c2)
			}()
			go func() {
				defer c2.Close()
				if splitAt > 0 && splitAt < len(data) {
					_, _ = c2.Write(data[:splitAt])
					_, _ = c2.Write(data[splitAt:])
				} else {
					_, _ = c2.Write(data)
				}
			}()
			_, _ = io.ReadAll(conn)
			_ = conn.Close()
		}
		runChunked(0)
		if len(data) > 1 {
			runChunked(len(data) / 2)
		}
	})
}
