package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"serval/design"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/ui"
)

// appVersion 是当前客户端版本号，与 mygo.json 中的 version 保持一致。
const appVersion = "0.6.12"

// defaultUpdateURL 是默认的 GitHub Releases 最新版本查询端点。
const defaultUpdateURL = "https://api.github.com/repos/jhzhang09/serval/releases/latest"

// ReleaseInfo 保存从远程 Release 获取的元数据。
type ReleaseInfo struct {
	Version     string    `json:"version"`      // 语义化版本号，如 "0.2.0"
	Title       string    `json:"title"`        // Release 标题
	Notes       string    `json:"notes"`        // 更新日志内容
	URL         string    `json:"url"`          // 网页或下载页面链接
	PublishedAt time.Time `json:"published_at"` // 发布时间
}

// githubReleaseResponse 对应 GitHub Releases latest API 的响应字段。
type githubReleaseResponse struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
}

type updateState int

const (
	updateIdle updateState = iota
	updateChecking
	updateAvailable
	updateLatest
	updateError
)

type updateModel struct {
	state         updateState
	checking      bool
	latest        *ReleaseInfo
	err           string
	lastChecked   time.Time
	sheetOpen     bool
	sheetFresh    bool
	pending       pendingAppUpdate
	installing    bool
	installed     bool
	downloaded    int64
	total         int64
	installErr    string
	installCancel context.CancelFunc
}

// appUpdater 抽象应用内自更新能力，正式运行时由 mygo.Updater 实现，测试里可注入假实现。
type appUpdater interface {
	Enabled() bool
	Check(ctx context.Context) (pendingAppUpdate, error)
	Relaunch()
}

// pendingAppUpdate 表示一个可通过应用内下载、校验并替换安装的新版本。
type pendingAppUpdate interface {
	Version() string
	Notes() string
	Date() time.Time
	Install(ctx context.Context, progress func(downloaded, total int64)) error
}

type mygoAppUpdater struct{}

func (mygoAppUpdater) Enabled() bool { return mygo.Updater.Enabled() }

func (mygoAppUpdater) Check(ctx context.Context) (pendingAppUpdate, error) {
	up, err := mygo.Updater.Check(ctx)
	if err != nil || up == nil {
		return nil, err
	}
	return mygoPendingUpdate{up: up}, nil
}

func (mygoAppUpdater) Relaunch() { mygo.App.Relaunch() }

type mygoPendingUpdate struct{ up *mygo.Update }

func (p mygoPendingUpdate) Version() string { return p.up.Version }
func (p mygoPendingUpdate) Notes() string   { return p.up.Notes }
func (p mygoPendingUpdate) Date() time.Time { return p.up.Date }
func (p mygoPendingUpdate) Install(ctx context.Context, progress func(downloaded, total int64)) error {
	return p.up.Install(ctx, progress)
}

// splitVersion 将版本字符串拆分为核心版本与 pre-release 标识。
// 例如 "0.2.0-beta.1" -> ("0.2.0", "beta.1")。
func splitVersion(v string) (string, string) {
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		return v[:idx], v[idx+1:]
	}
	return v, ""
}

// compareVersion 比较两个语义化版本号 v1 与 v2。
// 若 v1 > v2 返回 1；若 v1 < v2 返回 -1；若相等返回 0。
// 自动剥离前缀 "v" 或 "V" 以及首尾空格。
func compareVersion(v1, v2 string) int {
	v1 = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v1, "v"), "V"))
	v2 = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v2, "v"), "V"))

	core1, pre1 := splitVersion(v1)
	core2, pre2 := splitVersion(v2)

	parts1 := strings.Split(core1, ".")
	parts2 := strings.Split(core2, ".")
	maxLen := max(len(parts1), len(parts2))

	for i := 0; i < maxLen; i++ {
		num1, num2 := 0, 0
		if i < len(parts1) && parts1[i] != "" {
			num1, _ = strconv.Atoi(parts1[i])
		}
		if i < len(parts2) && parts2[i] != "" {
			num2, _ = strconv.Atoi(parts2[i])
		}
		if num1 > num2 {
			return 1
		}
		if num1 < num2 {
			return -1
		}
	}

	// 核心版本完全相同，比较 pre-release：正式版优先级高于预发布版（如 0.2.0 > 0.2.0-beta）
	if pre1 == "" && pre2 != "" {
		return 1
	}
	if pre1 != "" && pre2 == "" {
		return -1
	}
	if pre1 != "" && pre2 != "" {
		if pre1 > pre2 {
			return 1
		}
		if pre1 < pre2 {
			return -1
		}
	}
	return 0
}

// isNewerVersion 判断 remote 是否比 local 版本更高。
func isNewerVersion(remote, local string) bool {
	return compareVersion(remote, local) > 0
}

// fetchLatestRelease 通过 HTTP 请求获取最新 Release 信息。
func fetchLatestRelease(ctx context.Context, client *http.Client, apiURL string) (*ReleaseInfo, error) {
	if apiURL == "" {
		return nil, errors.New("更新服务地址未配置")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建更新检查请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "Serval-App/"+appVersion)

	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("网络连接失败，请检查网络设置: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, errors.New("未找到最新版本信息")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("检查更新服务返回异常状态 (%d)", resp.StatusCode)
	}

	var ghResp githubReleaseResponse
	if err := json.NewDecoder(resp.Body).Decode(&ghResp); err != nil {
		return nil, fmt.Errorf("解析版本信息失败: %w", err)
	}

	rawTag := strings.TrimSpace(ghResp.TagName)
	if rawTag == "" {
		return nil, errors.New("版本信息中未包含版本标签")
	}
	cleanVer := strings.TrimPrefix(strings.TrimPrefix(rawTag, "v"), "V")

	title := ghResp.Name
	if title == "" {
		title = "Serval v" + cleanVer
	}

	url := ghResp.HTMLURL
	if url == "" {
		url = "https://github.com/jhzhang09/serval/releases/tag/" + rawTag
	}

	return &ReleaseInfo{
		Version:     cleanVer,
		Title:       title,
		Notes:       ghResp.Body,
		URL:         url,
		PublishedAt: ghResp.PublishedAt,
	}, nil
}

// checkForUpdates 发起异步检查更新。
// manual 为 true 时表示由用户主动点击，无论成功与否均弹出反馈；
// manual 为 false 时表示启动等后台静默检测，仅在发现新版本时弹出，出错或已是最新时不打扰。
func (a *app) checkForUpdates(manual bool) {
	if a.update.installing {
		if manual {
			a.update.sheetOpen = true
			a.update.sheetFresh = true
		}
		return
	}
	if a.update.checking {
		return
	}
	useNativeUpdater := a.updater != nil && a.updater.Enabled()
	if !useNativeUpdater && a.updateURL == "" {
		if manual {
			a.toast(ui.Toast{Title: "检查更新失败", Description: "未配置更新检查地址", Type: "error"})
		}
		return
	}

	a.update.checking = true
	a.update.state = updateChecking
	if manual {
		a.update.err = ""
	}

	apiURL := a.updateURL
	updater := a.updater
	httpClient := a.httpClient
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		var (
			info    *ReleaseInfo
			pending pendingAppUpdate
			err     error
		)
		if useNativeUpdater {
			pending, err = updater.Check(ctx)
			if err != nil && apiURL != "" && strings.Contains(err.Error(), "404") {
				// 兼容尚未附带签名清单的历史 Release，回退到 GitHub Releases API 提示更新。
				pending = nil
				info, err = fetchLatestRelease(ctx, httpClient, apiURL)
			} else if err == nil && pending != nil {
				cleanVer := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(pending.Version()), "v"), "V")
				info = &ReleaseInfo{
					Version:     cleanVer,
					Title:       "Serval v" + cleanVer,
					Notes:       pending.Notes(),
					URL:         "https://github.com/jhzhang09/serval/releases/tag/v" + cleanVer,
					PublishedAt: pending.Date(),
				}
			}
		} else {
			info, err = fetchLatestRelease(ctx, httpClient, apiURL)
		}

		if a.post == nil {
			return
		}
		a.post(func() {
			a.update.checking = false
			a.update.lastChecked = time.Now()

			if err != nil {
				a.update.state = updateError
				a.update.err = err.Error()
				if manual {
					a.toast(ui.Toast{Title: "检查更新失败", Description: err.Error(), Type: "error"})
				}
				return
			}

			if info != nil && (pending != nil || isNewerVersion(info.Version, appVersion)) {
				cleanVer := strings.TrimPrefix(strings.TrimPrefix(info.Version, "v"), "V")
				a.update.state = updateAvailable
				a.update.latest = info
				a.update.pending = pending
				a.update.installed = false
				a.update.installErr = ""
				a.update.downloaded = 0
				a.update.total = 0
				if manual {
					// 用户主动检查时若此前跳过了同一版本，恢复提示并清除跳过标记
					if cleanVer != "" && a.local.SkippedVersion == cleanVer {
						next := a.local
						next.SkippedVersion = ""
						_ = a.saveLocal(next)
					}
					a.update.sheetOpen = true
					a.update.sheetFresh = true
					a.toast(ui.Toast{Title: fmt.Sprintf("发现新版本 v%s", info.Version)})
				} else if cleanVer == "" || a.local.SkippedVersion != cleanVer {
					a.update.sheetOpen = true
					a.update.sheetFresh = true
				}
			} else {
				a.update.state = updateLatest
				a.update.latest = info
				a.update.pending = nil
				if manual {
					a.toast(ui.Toast{Title: fmt.Sprintf("当前已是最新版本 (v%s)", appVersion)})
				}
			}
		})
	}()
}

// startInstallUpdate 在后台下载签名更新包（优先增量补丁）并替换安装。
func (a *app) startInstallUpdate() {
	if a.update.installing || a.update.pending == nil {
		return
	}
	up := a.update.pending
	ctx, cancel := context.WithCancel(context.Background())
	a.update.installing = true
	a.update.installed = false
	a.update.installErr = ""
	a.update.downloaded = 0
	a.update.total = 0
	a.update.installCancel = cancel

	var lastTick time.Time
	go func() {
		err := up.Install(ctx, func(downloaded, total int64) {
			if a.post == nil {
				return
			}
			now := time.Now()
			if now.Sub(lastTick) < 50*time.Millisecond && (total <= 0 || downloaded < total) {
				return
			}
			lastTick = now
			a.post(func() {
				if !a.update.installing {
					return
				}
				a.update.downloaded = downloaded
				a.update.total = total
			})
		})
		if a.post == nil {
			return
		}
		a.post(func() {
			a.update.installing = false
			a.update.installCancel = nil
			if errors.Is(err, context.Canceled) {
				return
			}
			if err != nil {
				a.update.installErr = friendlyUpdateInstallError(err)
				return
			}
			a.update.installed = true
			a.update.pending = nil
			a.update.installErr = ""
			a.toast(ui.Toast{Title: "更新已安装，重启后生效"})
		})
	}()
}

// cancelInstallUpdate 取消正在进行的更新包下载。
func (a *app) cancelInstallUpdate() {
	if a.update.installCancel != nil {
		a.update.installCancel()
		a.update.installCancel = nil
	}
	a.update.installing = false
}

// relaunchForUpdate 在应用内更新安装完成后重启应用进入新版本。
func (a *app) relaunchForUpdate() {
	if a.updater != nil {
		a.updater.Relaunch()
	}
}

// friendlyUpdateInstallError 把底层更新安装错误转为面向用户的中文提示。
func friendlyUpdateInstallError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "signature"):
		return "更新包签名校验失败，请前往 GitHub Releases 手动下载。"
	case strings.Contains(msg, "cannot write next to the app"):
		return "当前安装目录没有写入权限，请前往 GitHub Releases 手动下载安装。"
	case strings.Contains(msg, "404") || strings.Contains(msg, "Not Found"):
		return "未找到当前平台的更新文件，请前往 GitHub Releases 手动下载。"
	default:
		return "下载或安装更新失败，请重试或前往 GitHub Releases 手动下载。"
	}
}

// updateDialog 渲染发现新版本时的更新卡片浮层。
func (a *app) updateDialog(c *ui.Context, colors design.Colors) {
	if !a.update.sheetOpen || a.update.latest == nil || a.setup.open {
		return
	}
	t := c.Theme()
	info := a.update.latest
	cleanVer := strings.TrimPrefix(strings.TrimPrefix(info.Version, "v"), "V")
	downloadURL := info.URL
	if downloadURL == "" {
		downloadURL = "https://github.com/jhzhang09/serval/releases/latest"
	}
	_, windowH := c.Size()
	notesMaxH := float32(220)
	if windowH > 0 {
		notesMaxH = min(max(windowH-320, 120), 360)
	}
	sheet(c, colors, &a.update.sheetOpen, &a.update.sheetFresh, 540, 22, func() {
		ui.Column(c).Gap(14).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Icon(c, design.Icon("sparkles")).FontSize(20).TextColor(t.Accent)
				verText := fmt.Sprintf("发现新版本 v%s", cleanVer)
				ui.Text(c, verText).FontSize(design.TextHeading).FontWeight(600).Grow(1)
				ui.Text(c, "当前 v"+appVersion).FontSize(design.TextSmall).TextColor(t.TextMuted)
				if !info.PublishedAt.IsZero() {
					ui.Text(c, "· "+info.PublishedAt.Format("2006-01-02")).FontSize(design.TextSmall).TextColor(t.TextMuted)
				}
			})

			if notes := extractUpdateNotes(info.Notes); notes != "" {
				ui.Column(c).Padding(10).Radius(design.RadiusRow).Background(colors.Chip).Gap(6).Children(func() {
					ui.Text(c, "更新日志").FontSize(design.TextSmall).TextColor(t.TextMuted).FontWeight(600)
					ui.Scroll(c.Key("updateNotesScroll")).MaxHeight(notesMaxH).Children(func() {
						renderMarkdownBlocks(c, colors, notes, markdownRenderOptions{
							bodyFontSize:    design.TextSmall,
							smallFontSize:   design.TextSmall,
							headingFontSize: design.TextBody + 1,
							blockGap:        6,
							firstColWidth:   132,
						})
					})
				})
			}

			switch {
			case a.update.installed:
				ui.Column(c).Padding(10).Radius(design.RadiusRow).Background(colors.Hover).Gap(6).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Icon(c, design.Icon("sparkles")).FontSize(14).TextColor(colors.Live)
						ui.Text(c, "新版本已下载并准备就绪，重启后即可使用。").FontSize(design.TextSmall).FontWeight(500).TextColor(t.Text)
					})
				})
			case a.update.installing:
				ui.Column(c).Padding(10).Radius(design.RadiusRow).Background(colors.Hover).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						loading.Arc(c, loading.Options{Size: 13, Color: t.Accent}).Shrink(0)
						ui.Text(c, "正在下载并校验更新…").FontSize(design.TextSmall).TextColor(t.Text).Grow(1)
						if a.update.total > 0 {
							pct := min(100, int(a.update.downloaded*100/a.update.total))
							ui.Text(c, fmt.Sprintf("%s / %s (%d%%)",
								formatBytes(uint64(max(0, a.update.downloaded))),
								formatBytes(uint64(a.update.total)), pct)).
								FontSize(design.TextSmall).FontFeatures("tnum").TextColor(t.TextMuted)
						} else if a.update.downloaded > 0 {
							ui.Text(c, formatBytes(uint64(a.update.downloaded))).
								FontSize(design.TextSmall).FontFeatures("tnum").TextColor(t.TextMuted)
						}
					})
					var ratio float32
					if a.update.total > 0 {
						ratio = min(1, max(0, float32(a.update.downloaded)/float32(a.update.total)))
					}
					ui.Box(c).Height(5).Radius(3).Background(colors.Chip).Clip().Children(func() {
						if ratio > 0 {
							ui.Box(c).FillHeight().WidthPercent(ratio * 100).Radius(3).Background(t.Accent)
						}
					})
				})
			case a.update.pending != nil:
				ui.Column(c).Padding(10).Radius(design.RadiusRow).Background(colors.Hover).Gap(8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Icon(c, design.Icon("arrow-down")).FontSize(14).TextColor(t.Accent)
						ui.Text(c, "支持应用内签名增量更新（自动校验签名并替换安装）。").FontSize(design.TextSmall).TextColor(t.Text)
					})
					if runtime.GOOS == "darwin" {
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, "brew upgrade serval").FontSize(design.TextSmall).Font(design.FontTerminal).
								TextColor(t.Accent).Grow(1).SingleLine().Ellipsis("…")
							ui.Button(c.Key("updateCopyBrew"), "复制升级命令").Height(26).Padding(0, 10).OnClick(func() {
								c.WriteClipboard("brew upgrade serval")
								a.toast(ui.Toast{Title: "已复制 Homebrew 升级命令"})
							})
						})
					}
					if a.update.installErr != "" {
						ui.Text(c, a.update.installErr).FontSize(design.TextSmall).TextColor(colors.Danger).Selectable()
					}
				})
			default:
				// 不支持自更新的环境（如包管理器安装、开发构建、或旧版无签名清单 Release）：展示平台升级指引
				if runtime.GOOS == "darwin" {
					ui.Column(c).Padding(10).Radius(design.RadiusRow).Background(colors.Hover).Gap(8).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Icon(c, design.Icon("terminal")).FontSize(14).TextColor(t.Accent)
							ui.Text(c, "macOS 推荐使用 Homebrew 升级（自动避开拦截）：").FontSize(design.TextSmall).TextColor(t.Text)
						})
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, "brew upgrade serval").FontSize(design.TextSmall).Font(design.FontTerminal).
								TextColor(t.Accent).Grow(1).SingleLine().Ellipsis("…")
							ui.Button(c.Key("updateCopyBrew"), "复制升级命令").Height(26).Padding(0, 10).OnClick(func() {
								c.WriteClipboard("brew upgrade serval")
								a.toast(ui.Toast{Title: "已复制 Homebrew 升级命令"})
							})
						})
					})
				} else {
					ui.Column(c).Padding(10).Radius(design.RadiusRow).Background(colors.Hover).Gap(8).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Icon(c, design.Icon("external-link")).FontSize(14).TextColor(t.Accent)
							ui.Text(c, "请从 GitHub Releases 下载对应平台的安装包：").FontSize(design.TextSmall).TextColor(t.Text)
						})
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, downloadURL).FontSize(design.TextSmall).Font(design.FontTerminal).
								TextColor(t.Accent).Grow(1).SingleLine().Ellipsis("…").Tooltip(downloadURL)
							ui.Button(c.Key("updateCopyURL"), "复制下载链接").Height(26).Padding(0, 10).OnClick(func() {
								c.WriteClipboard(downloadURL)
								a.toast(ui.Toast{Title: "已复制下载链接"})
							})
						})
					})
				}
			}

			ui.Row(c).Justify(ui.End).Gap(8).Children(func() {
				switch {
				case a.update.installed:
					ui.Button(c.Key("updateRestartLater"), "稍后重启").OnClick(func() {
						a.update.sheetOpen = false
					})
					ui.PrimaryButton(c.Key("updateRelaunchNow"), "立即重启").OnClick(func() {
						a.update.sheetOpen = false
						a.relaunchForUpdate()
					})
				case a.update.installing:
					ui.Button(c.Key("updateCancelInstall"), "取消下载").OnClick(func() {
						a.cancelInstallUpdate()
					})
					ui.Button(c.Key("updateDismiss"), "后台下载").OnClick(func() {
						a.update.sheetOpen = false
					})
				case a.update.pending != nil:
					ui.Button(c.Key("updateSkipVersion"), "跳过此版本").OnClick(func() {
						if cleanVer != "" {
							next := a.local
							next.SkippedVersion = cleanVer
							if err := a.saveLocal(next); err != nil {
								a.toast(ui.Toast{Title: "保存设置失败", Description: err.Error(), Type: "error"})
								return
							}
						}
						a.update.sheetOpen = false
					})
					ui.Button(c.Key("updateDismiss"), "稍后再说").OnClick(func() {
						a.update.sheetOpen = false
					})
					ui.Button(c.Key("updateOpenDownload"), "前往 GitHub").OnClick(func() {
						if a.openURL == nil || a.openURL(downloadURL) != nil {
							c.WriteClipboard(downloadURL)
							a.toast(ui.Toast{Title: "无法打开浏览器，已复制下载链接"})
						}
						a.update.sheetOpen = false
					})
					ui.PrimaryButton(c.Key("updateInstallNow"), "立即更新").OnClick(func() {
						a.startInstallUpdate()
					})
				default:
					ui.Button(c.Key("updateSkipVersion"), "跳过此版本").OnClick(func() {
						if cleanVer != "" {
							next := a.local
							next.SkippedVersion = cleanVer
							if err := a.saveLocal(next); err != nil {
								a.toast(ui.Toast{Title: "保存设置失败", Description: err.Error(), Type: "error"})
								return
							}
						}
						a.update.sheetOpen = false
					})
					ui.Button(c.Key("updateDismiss"), "稍后再说").OnClick(func() {
						a.update.sheetOpen = false
					})
					ui.PrimaryButton(c.Key("updateOpenDownload"), "前往 GitHub 下载").OnClick(func() {
						if a.openURL == nil || a.openURL(downloadURL) != nil {
							c.WriteClipboard(downloadURL)
							a.toast(ui.Toast{Title: "无法打开浏览器，已复制下载链接"})
						}
						a.update.sheetOpen = false
					})
				}
			})
		})
	})
	if !a.update.sheetOpen {
		a.update.sheetOpen = false
	}
}

// stripHTMLComments 移除 GitHub Release 说明中的 HTML 注释（例如自动生成标记）。
func stripHTMLComments(s string) string {
	for {
		start := strings.Index(s, "<!--")
		if start < 0 {
			break
		}
		end := strings.Index(s[start+4:], "-->")
		if end < 0 {
			s = s[:start]
			break
		}
		s = s[:start] + s[start+4+end+3:]
	}
	return strings.TrimSpace(s)
}

// isHorizontalRule 判断一行是否为独立的 Markdown 分隔线（---、***、___）。
func isHorizontalRule(line string) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != ch && trimmed[i] != ' ' {
			return false
		}
	}
	return true
}

// isDownloadsHeading 判断二级标题是否为下载说明块（如 "## Downloads · 下载"）。
func isDownloadsHeading(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "##") || strings.HasPrefix(trimmed, "###") {
		return false
	}
	title := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "##")))
	return strings.HasPrefix(title, "downloads") || strings.HasPrefix(title, "下载")
}

// extractUpdateNotes 从 GitHub Release 说明中提取真正的更新日志，
// 剔除各端安装包下载表格（## Downloads · 下载）与 HTML 注释，避免与弹窗底部的下载指引重复。
func extractUpdateNotes(raw string) string {
	cleaned := strings.ReplaceAll(stripHTMLComments(raw), "\r\n", "\n")
	if cleaned == "" {
		return ""
	}
	lines := strings.Split(cleaned, "\n")
	var kept []string
	skipDownloads := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "##") && !strings.HasPrefix(trimmed, "###") {
			if isDownloadsHeading(trimmed) {
				skipDownloads = true
				continue
			}
			skipDownloads = false
		}
		if skipDownloads {
			continue
		}
		kept = append(kept, line)
	}

	// 去掉首尾的空行与分隔线，并将连续多余空行压缩为单个空行。
	for len(kept) > 0 && (strings.TrimSpace(kept[0]) == "" || isHorizontalRule(kept[0])) {
		kept = kept[1:]
	}
	for len(kept) > 0 && (strings.TrimSpace(kept[len(kept)-1]) == "" || isHorizontalRule(kept[len(kept)-1])) {
		kept = kept[:len(kept)-1]
	}

	var out []string
	blank := false
	for _, line := range kept {
		if strings.TrimSpace(line) == "" {
			if !blank {
				out = append(out, "")
				blank = true
			}
			continue
		}
		blank = false
		out = append(out, line)
	}
	result := strings.TrimSpace(strings.Join(out, "\n"))
	if result == "" {
		return ""
	}

	// 若过滤后只剩孤立的 Full Changelog 对比链接，视为无有效更新日志，避免展示空壳区域。
	nonEmpty := 0
	onlyCompare := true
	for _, line := range out {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		nonEmpty++
		if !strings.HasPrefix(t, "**Full Changelog**:") {
			onlyCompare = false
			break
		}
	}
	if nonEmpty > 0 && onlyCompare {
		return ""
	}
	return result
}
