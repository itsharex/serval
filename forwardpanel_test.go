package main

import (
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"serval/core/hosts"
)

func localEcho(t *testing.T) (host string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(conn, conn)
				conn.Close()
			}()
		}
	}()
	tcp := ln.Addr().(*net.TCPAddr)
	return tcp.IP.String(), tcp.Port
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func TestNormalizeForwardBind(t *testing.T) {
	if got, msg := normalizeForwardBind(" localhost "); got != "127.0.0.1" || msg != "" {
		t.Fatalf("localhost 应规范成回环，得到 %q %q", got, msg)
	}
	if got, msg := normalizeForwardBind(""); got != "127.0.0.1" || msg != "" {
		t.Fatalf("空地址应规范成回环，得到 %q %q", got, msg)
	}
	if _, msg := normalizeForwardBind("example.com"); msg == "" {
		t.Fatal("域名不能当监听地址")
	}
	if got, msg := normalizeForwardBind("0.0.0.0"); got != "0.0.0.0" || msg != "" {
		t.Fatalf("明确写出的地址应保留，得到 %q %q", got, msg)
	}
}

func dialFails(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
	if err != nil {
		return true
	}
	conn.Close()
	return false
}

// 规则进保险库、随主机连接自动开启，可以手动停止和再启动，删除前可以取消。
func TestForwardRuleAddStartStopDelete(t *testing.T) {
	h := newHarness(t)
	echoHost, echoPort := localEcho(t)
	listenPort := freeLoopbackPort(t)

	h.click("端口转发")
	h.tt.Frame()
	h.click("添加转发")
	h.tt.Frame()
	h.click("动态转发")
	h.tt.Frame()
	if h.tt.HasText("目标地址") {
		t.Fatal("动态转发不应要求目标地址")
	}
	h.click("本地转发")
	h.tt.Frame()

	p := &h.a.forwardPanel
	p.name.Set("fwd-db")
	p.bindHost.Set("127.0.0.1")
	p.bindPort.Set(strconv.Itoa(listenPort))
	p.targetHost.Set(echoHost)
	p.targetPort.Set(strconv.Itoa(echoPort))
	p.hostID.Set(h.devHost().ID)
	p.kind.Set(0)
	h.tt.Frame()
	h.click("保存转发")
	h.tt.Frame()
	if h.a.forwardPanel.editing.Peek() || h.a.forwardPanel.err.Peek() != "" || len(h.a.forwards) != 1 {
		t.Fatalf("应保存一条规则: editing=%v err=%q forwards=%+v", h.a.forwardPanel.editing.Peek(), h.a.forwardPanel.err.Peek(), h.a.forwards)
	}
	if !h.tt.HasText("连接 dev 后自动开启") {
		t.Fatalf("未连接时应说明会自动开启: %q", h.tt.Texts())
	}
	if h.vaultFileContains("fwd-db") {
		t.Fatal("转发规则不应以明文出现在保险库文件里")
	}
	h.click("完成")
	h.tt.Frame()

	h.connectDev()
	var addr string
	h.pump("自动开启", func() bool {
		for _, live := range h.a.tunnels {
			if live != nil && live.tunnel != nil && strings.HasPrefix(live.tunnel.Addr(), "127.0.0.1:") {
				addr = live.tunnel.Addr()
				return true
			}
		}
		return false
	})
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if string(buf) != "ping" {
		t.Fatalf("经转发得到 %q", buf)
	}

	h.click("端口转发")
	h.tt.Frame()
	if !h.tt.HasText("监听 " + addr) {
		t.Fatalf("列表应显示正在监听: %q", h.tt.Texts())
	}
	h.click("停止 fwd-db")
	h.pump("停止转发", func() bool { return len(h.a.tunnels) == 0 && dialFails(addr) })

	h.click("启动 fwd-db")
	h.pump("再次启动", func() bool { return len(h.a.tunnels) == 1 })

	// 保存正在监听的规则要等旧端口放开再听，否则会报端口占用。
	h.click("fwd-db")
	h.tt.Frame()
	if !h.a.forwardPanel.editing.Peek() {
		t.Fatal("点名称应进入编辑")
	}
	h.click("保存转发")
	var again string
	h.pump("保存后重新监听", func() bool {
		if h.a.forwardPanel.err.Peek() != "" || len(h.a.tunnels) != 1 {
			return false
		}
		for _, live := range h.a.tunnels {
			if live != nil && live.tunnel != nil && strings.HasPrefix(live.tunnel.Addr(), "127.0.0.1:") {
				again = live.tunnel.Addr()
				return true
			}
		}
		return false
	})
	conn, err = net.DialTimeout("tcp", again, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err = conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf = make([]byte, 4)
	if _, err = io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if string(buf) != "ping" {
		t.Fatalf("重新监听后得到 %q", buf)
	}

	h.click("删除 fwd-db")
	h.tt.Frame()
	h.click("取消")
	h.tt.Frame()
	if len(h.a.forwards) != 1 {
		t.Fatal("取消删除后规则应还在")
	}
	h.click("删除 fwd-db")
	h.tt.Frame()
	h.click("删除")
	h.tt.Frame()
	if len(h.a.forwards) != 0 || len(h.a.tunnels) != 0 {
		t.Fatalf("删除后应没有规则和监听: forwards=%d tunnels=%d err=%q", len(h.a.forwards), len(h.a.tunnels), h.a.forwardPanel.err.Peek())
	}
}

func TestForwardLongNameAndHostSelect(t *testing.T) {
	h := newHarness(t)
	h.tt.Resize(1100, 720)
	longName := strings.Repeat("超长端口转发规则名称-", 5) + "tail"
	if err := h.a.apply(forwardChange(hosts.Forward{
		ID:         "f-long",
		Name:       longName,
		Kind:       hosts.ForwardLocal,
		BindHost:   "127.0.0.1",
		BindPort:   freeLoopbackPort(t),
		TargetHost: "127.0.0.1",
		TargetPort: 5432,
	})); err != nil {
		t.Fatal(err)
	}
	h.click("端口转发")
	h.tt.Frame()
	runBox, okRun := h.tt.Find("启动 " + longName)
	delBox, okDel := h.tt.Find("删除 " + longName)
	if !okRun || !okDel {
		t.Fatalf("找不到启停或删除按钮: okRun=%v okDel=%v texts=%q", okRun, okDel, h.tt.Texts())
	}
	if delBox.X+delBox.W > 1100 || delBox.W > 40 {
		t.Fatalf("删除图标按钮布局异常（未保持紧凑或超出窗口）: run=%+v del=%+v", runBox, delBox)
	}
	if runBox.W > 90 {
		t.Fatalf("启停按钮应保持紧凑文案: run=%+v", runBox)
	}
	// 编辑页绑定主机下拉框显示主机名与目标地址
	h.click(longName)
	h.tt.Frame()
	if !h.tt.HasText("不自动开启") {
		t.Fatalf("编辑页应展示自动开启下拉框: %q", h.tt.Texts())
	}
}
