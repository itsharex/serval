package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"serval/core/hosts"
	"serval/core/sshconn"
	"serval/internal/devsshd"

	"github.com/egoist/mygo/ui"
	"golang.org/x/crypto/ssh"
)

// 只有网络类错误值得自动重试；认证和主机密钥类错误重试只会重复失败。
func TestReconnectRetryable(t *testing.T) {
	permanent := []error{
		&sshconn.HostKeyChangedError{Host: "x"},
		fmt.Errorf("跳板机：%w", sshconn.ErrHostKeyRejected),
		sshconn.ErrAuthFailed,
		&sshconn.HopError{Hop: 0, Host: "b", Err: sshconn.ErrAuthFailed},
		sshconn.ErrNoAuthMethod,
		sshconn.ErrKeyEncrypted,
		sshconn.ErrBadPassphrase,
	}
	for _, err := range permanent {
		if reconnectRetryable(err) {
			t.Errorf("%v 不应自动重试", err)
		}
	}
	for _, err := range []error{io.EOF, errors.New("dial tcp: connection refused"), errors.New("连接超时")} {
		if !reconnectRetryable(err) {
			t.Errorf("%v 应自动重试", err)
		}
	}
}

// 服务器换了主机密钥（可能被冒充）时，自动重连立即停止并说明原因，不会一直重试。
func TestAutoReconnectStopsOnHostKeyChange(t *testing.T) {
	h := newHarness(t)
	h.a.pingInterval = 50 * time.Millisecond
	h.a.reconnectBaseDelay = 50 * time.Millisecond
	tb := h.connectDev()

	addr := h.server.Addr().String()
	h.server.Close()
	h.pump("开始重连", func() bool { return tb.reconnecting })

	impostor, err := devsshd.Start(devsshd.Options{Addr: addr, Password: testPassword}) // 新的主机密钥
	if err != nil {
		t.Skipf("端口被占用: %v", err)
	}
	defer impostor.Close()
	h.pump("停止重连", func() bool { return !tb.reconnecting })
	if !strings.Contains(h.a.notice.Peek(), "主机密钥和上次不同") || !strings.Contains(h.a.notice.Peek(), "已停止自动重连") {
		t.Fatalf("应说明停止原因: %q", h.a.notice.Peek())
	}
	attempt := tb.reconnectAttempt
	time.Sleep(300 * time.Millisecond) // 重试间隔是 50 ms，停止后不应再有新的尝试
	h.pump("确认没有新的尝试", func() bool { return true })
	if tb.reconnecting || tb.reconnectAttempt != attempt {
		t.Fatalf("停止后不应继续重试: reconnecting=%v attempt=%d→%d", tb.reconnecting, attempt, tb.reconnectAttempt)
	}
}

// 用户在 shell 里输入 exit 是会话结束，不是断线，不应自动重连。
func TestExitDoesNotAutoReconnect(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	h.a.pingInterval = 50 * time.Millisecond
	tb.focus.term.Send([]byte("exit\n"))
	h.pump("会话结束提示", func() bool { return h.tt.HasText(tb.host.Name + " 的会话已结束") })
	if tb.reconnecting {
		t.Fatal("exit 不应触发自动重连")
	}
}

// 恢复会话时连接并行完成，先连上的不一定在前：标签按上次的位置排列，
// 只切换到上次激活的标签，不抢走用户在恢复期间打开的标签。
func TestRestoredTabsKeepOrderAndActive(t *testing.T) {
	a := newApp()
	a.restoreActive = 2
	second := &tab{id: 2, restoreSlot: 2}
	third := &tab{id: 3, restoreSlot: 3}
	first := &tab{id: 1, restoreSlot: 1}
	a.insertRestoredTab(third) // 第三个最先连上
	if a.current() != third {
		t.Fatal("还没有标签时，第一个连上的成为当前标签")
	}
	a.insertRestoredTab(second) // 上次激活的是第二个
	if a.current() != second {
		t.Fatal("上次激活的标签连上后应切换过去")
	}
	user := &tab{id: 9} // 恢复过程中用户自己打开的标签
	a.insertRestoredTab(user)
	if a.current() != user {
		t.Fatal("用户打开的标签应成为当前标签")
	}
	a.insertRestoredTab(first)
	if a.current() != user {
		t.Fatal("后连上的恢复标签不应抢走用户的当前标签")
	}
	var order []int
	for _, t := range a.tabs {
		order = append(order, t.id)
	}
	if fmt.Sprint(order) != "[1 2 3 9]" {
		t.Fatalf("标签顺序 = %v，期望 [1 2 3 9]", order)
	}
}

// 网络卡住（不是断开）时旧 shell 还活着，重连成功后关闭旧终端才会触发它的退出事件。
// 这个迟到的事件不能把窗格里已经换上的新会话标成已结束。
func TestStaleShellExitIsIgnored(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	p := tb.focus
	stale := &sshconn.Shell{} // 已被替换掉的旧 shell
	h.a.paneEnded(tb, p, stale)
	if p.ended || tb.reconnecting {
		t.Fatalf("旧 shell 的退出事件不应影响新会话: ended=%v reconnecting=%v", p.ended, tb.reconnecting)
	}
	h.a.paneEnded(tb, p, p.shell) // 当前 shell 的退出照常处理
	if !p.ended {
		t.Fatal("当前 shell 退出时窗格应标记为已结束")
	}
}

// 在已经断连的终端窗格里按 Enter 应触发重新连接，替换出新的可用会话；
// 处于自动重连中或焦点在查找框等输入控件时，Enter 不应误触发重连。
func TestEnterReconnectsEndedTerminal(t *testing.T) {
	h := newHarness(t)
	tb := h.connectDev()
	tb.focus.term.Send([]byte("exit\n"))
	h.pump("终端进入已断开状态", func() bool {
		return tb.focus.ended && h.tt.HasText("按 Enter 重连")
	})

	// 正在自动重连时按 Enter 不应重复替换标签页
	tb.reconnecting = true
	tb.emitReconnect()
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	if h.a.current() != tb {
		t.Fatal("自动重连期间按 Enter 不应替换标签页")
	}
	tb.reconnecting = false
	tb.emitReconnect()
	h.tt.Frame()

	// 查找栏打开并聚焦时按 Enter 应留在查找栏，不应误触发重连
	h.a.openSearch(tb)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	if h.a.current() != tb {
		t.Fatal("焦点在查找栏时按 Enter 不应触发终端重连")
	}
	tb.focus.searchOpen.Set(false)
	tb.focus.termEl.Focus()
	h.tt.Frame()

	// 焦点回到已断连的终端后按 Enter 应触发重连并恢复为新的可用会话
	h.tt.Key(0, ui.KeyEnter)
	h.pump("按 Enter 重新连接完成", func() bool {
		cur := h.a.current()
		return cur != nil && cur != tb && !cur.focus.ended && cur.client != nil
	})
	cur := h.a.current()
	cur.focus.term.Send([]byte("echo enter-reconnected-$((3+4))\n"))
	h.pump("重连后的终端可用", func() bool {
		return strings.Contains(cur.focus.term.Text(), "enter-reconnected-7")
	})
}

func newTestHostSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func listenLoopbackWithRetry(t *testing.T, addr string) net.Listener {
	t.Helper()
	var ln net.Listener
	var err error
	for range 20 {
		ln, err = net.Listen("tcp", addr)
		if err == nil {
			return ln
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("监听 %s 失败: %v", addr, err)
	return nil
}

func startDevSSHDWithRetry(t *testing.T, opts devsshd.Options) *devsshd.Server {
	t.Helper()
	var srv *devsshd.Server
	var err error
	for range 20 {
		srv, err = devsshd.Start(opts)
		if err == nil {
			return srv
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("启动 devsshd(%s) 失败: %v", opts.Addr, err)
	return nil
}

// 握手成功后服务器对 "shell" 请求故意不回包时，自动重连的 OpenShell 必须在后台超时退出，
// 绝不能阻塞 UI 主线程，且恢复正常服务端后能自动重连成功。
func TestAutoReconnectOpenShellStallDoesNotBlockMainThread(t *testing.T) {
	signer := newTestHostSigner(t)
	srv1 := startDevSSHDWithRetry(t, devsshd.Options{HostKeys: []ssh.Signer{signer}, Password: testPassword})
	addr := srv1.Addr().String()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, hosts.Host{
		ID:      "stall-host",
		Name:    "stall",
		Address: host,
		Port:    port,
		User:    "dev",
		Auth:    hosts.AuthPassword,
	})
	h.a.pingInterval = 50 * time.Millisecond
	h.a.reconnectBaseDelay = 50 * time.Millisecond
	h.a.openShellTimeout = 150 * time.Millisecond

	h.click("stall")
	h.pump("密码询问", func() bool { return h.a.auth.open.Peek() })
	h.a.auth.secret.Set(testPassword)
	h.tt.Frame()
	h.click("连接")
	h.pump("主机密钥询问", func() bool { return len(h.a.prompts) > 0 })
	h.click("信任并连接")
	h.pump("会话建立", func() bool { return len(h.a.tabs) == 1 })
	tb := h.a.tabs[0]

	// 断开第一台服务器，触发自动重连。
	srv1.Close()
	h.pump("开始重连", func() bool { return tb.reconnecting })

	// 在同一地址启动会接受认证但卡死 "shell" 请求的服务端。
	srvCfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if string(password) == testPassword {
				return nil, nil
			}
			return nil, errors.New("bad password")
		},
	}
	srvCfg.AddHostKey(signer)

	ln := listenLoopbackWithRetry(t, addr)
	stallDone := make(chan struct{})
	var stallCloseOnce sync.Once
	var stallWG sync.WaitGroup
	closeStallServer := func() {
		stallCloseOnce.Do(func() {
			close(stallDone)
			_ = ln.Close()
			stallWG.Wait()
		})
	}
	t.Cleanup(closeStallServer)

	var shellStalled atomic.Bool
	stallWG.Add(1)
	go func() {
		defer stallWG.Done()
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			stallWG.Add(1)
			go func(c net.Conn) {
				defer stallWG.Done()
				defer c.Close()
				sconn, chans, reqs, err := ssh.NewServerConn(c, srvCfg)
				if err != nil {
					return
				}
				defer sconn.Close()
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unknown")
						continue
					}
					ch, reqs, err := newCh.Accept()
					if err != nil {
						continue
					}
					stallWG.Add(1)
					go func(ch ssh.Channel, reqs <-chan *ssh.Request) {
						defer stallWG.Done()
						defer ch.Close()
						for {
							select {
							case <-stallDone:
								return
							case req, ok := <-reqs:
								if !ok {
									return
								}
								switch req.Type {
								case "pty-req":
									if req.WantReply {
										_ = req.Reply(true, nil)
									}
								case "shell":
									shellStalled.Store(true)
									<-stallDone
									return
								default:
									if req.WantReply {
										_ = req.Reply(false, nil)
									}
								}
							}
						}
					}(ch, reqs)
				}
			}(rawConn)
		}
	}()

	// 主线程帧循环必须保持响应，且 OpenShell 超时后应继续递增重试次数。
	h.pump("重连触发 OpenShell 卡死", func() bool { return shellStalled.Load() })
	beforeAttempt := tb.reconnectAttempt
	h.pump("OpenShell 超时后推进下一轮重连", func() bool { return tb.reconnectAttempt > beforeAttempt })

	// 换回正常服务端，验证自动重连能恢复可用终端。
	closeStallServer()
	srv2 := startDevSSHDWithRetry(t, devsshd.Options{Addr: addr, HostKeys: []ssh.Signer{signer}, Password: testPassword})
	defer srv2.Close()

	h.pump("自动重连恢复完成", func() bool { return !tb.reconnecting && !tb.focus.ended && tb.client != nil })
	tb.focus.term.Send([]byte("echo reconnect-after-stall-$((2+3))\n"))
	h.pump("恢复后的终端可用", func() bool {
		return strings.Contains(tb.focus.term.Text(), "reconnect-after-stall-5")
	})
}

// 分屏打开第二个终端时若远端对 "shell" 请求卡死，必须在超时后恢复 splitting 状态并给出提示，
// 不得让界面或分屏锁永久卡住。
func TestSplitOpenShellTimeoutRecoversSplittingFlag(t *testing.T) {
	signer := newTestHostSigner(t)
	srvCfg := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if string(password) == testPassword {
				return nil, nil
			}
			return nil, errors.New("bad password")
		},
	}
	srvCfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
	})

	var shellCount atomic.Int32
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				sconn, chans, reqs, err := ssh.NewServerConn(c, srvCfg)
				if err != nil {
					return
				}
				defer sconn.Close()
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unknown")
						continue
					}
					ch, reqs, err := newCh.Accept()
					if err != nil {
						continue
					}
					wg.Add(1)
					go func(ch ssh.Channel, reqs <-chan *ssh.Request) {
						defer wg.Done()
						defer ch.Close()
						for {
							select {
							case <-done:
								return
							case req, ok := <-reqs:
								if !ok {
									return
								}
								switch req.Type {
								case "pty-req":
									if req.WantReply {
										_ = req.Reply(true, nil)
									}
								case "shell":
									if shellCount.Add(1) == 1 {
										if req.WantReply {
											_ = req.Reply(true, nil)
										}
									} else {
										// 第二个窗格故意不回包，触发 OpenShellContext 超时。
										<-done
										return
									}
								default:
									if req.WantReply {
										_ = req.Reply(false, nil)
									}
								}
							}
						}
					}(ch, reqs)
				}
			}(rawConn)
		}
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	h := newHarness(t, hosts.Host{
		ID:      "split-stall",
		Name:    "split-stall",
		Address: host,
		Port:    port,
		User:    "dev",
		Auth:    hosts.AuthPassword,
	})
	h.a.openShellTimeout = 150 * time.Millisecond

	h.click("split-stall")
	h.pump("密码询问", func() bool { return h.a.auth.open.Peek() })
	h.a.auth.secret.Set(testPassword)
	h.tt.Frame()
	h.click("连接")
	h.pump("主机密钥询问", func() bool { return len(h.a.prompts) > 0 })
	h.click("信任并连接")
	h.pump("会话建立", func() bool { return len(h.a.tabs) == 1 })
	tb := h.a.tabs[0]

	h.a.split(tb, true)
	h.pump("分屏超时恢复 splitting 状态", func() bool { return !tb.splitting && h.a.notice.Peek() != "" })
	if !strings.Contains(h.a.notice.Peek(), "拆分窗格失败") || !strings.Contains(h.a.notice.Peek(), "连接超时") {
		t.Fatalf("期望分屏超时提示，实际为 %q", h.a.notice.Peek())
	}
	if tb.root.leaves() != 1 {
		t.Fatalf("分屏失败后应保持 1 个窗格，实际为 %d", tb.root.leaves())
	}
}
