// Package design 定义 Serval 的视觉规范：配色、字体、图标和主机斑纹。
//
// 风格是冷调、通透的玻璃感：窗口底是一层从上到下的冷色渐变，右上角有一圈靛蓝色的光，
// 侧栏透出系统的毛玻璃；终端放在白色（深色模式下是石墨色）的圆角卡片里，靠细边和
// 柔和的阴影浮在底上。全界面只有靛蓝一种强调色，红色只留给生产环境和危险操作。
//
// 做法参考了 Kero（github.com/egoist/kero，MIT）的“底色渐变加卡片”，具体数值是 Serval 自己的。
package design

import (
	"embed"
	"io/fs"
	"strings"
	"sync"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 字号。用系统字体（SF Pro、苹方等），中英文的字形和字重都更统一。
const (
	TextSmall   float32 = 11.5
	TextBody    float32 = 13
	TextHeading float32 = 15
	TextDisplay float32 = 26
)

// 圆角和间距。层级越高圆角越大：卡片 > 行和按钮 > 小标签。
const (
	RadiusCard float32 = 12
	RadiusRow  float32 = 8
	RadiusChip float32 = 6
	// Gap 是卡片之间、卡片和窗口边缘之间的空隙。
	Gap float32 = 8
)

// Colors 是 ui.Theme 之外的界面颜色。
type Colors struct {
	Dark bool
	// Wash 是窗口的底色渐变，Glow 是叠在上面、从右上角散开的光。
	Wash, Glow ui.LinearGradient
	// Card 是终端、文件抽屉这类内容卡片的底，CardBorder 和 CardShadow 让它浮起来。
	Card, CardBorder, CardShadow s.Color
	// Hairline 是卡片内部的分隔线。
	Hairline s.Color
	// Hover 是列表行悬停时的底；Selected 和 SelectedShadow 是选中行“浮起”的样子。
	Hover, Selected, SelectedShadow s.Color
	// TextFaint 用于计数、快捷键提示这类最次要的文字。
	TextFaint s.Color
	// Chip 是小标签的底。
	Chip s.Color
	// Danger 标记生产环境和危险操作，DangerSoft 是它的浅底。
	Danger, DangerSoft s.Color
	// Live 表示连接正常。
	Live s.Color
	// Veil 盖在未激活的窗格上。
	Veil s.Color
	// Scrim 是弹窗背后压暗整个窗口的一层，玻璃面板透出的就是它和下面的界面。
	Scrim s.Color
}

func wash(top, bottom string) ui.LinearGradient {
	return ui.LinearGradient{Angle: 180, Oklab: true, Stops: []ui.GradientStop{
		{Color: s.Hex(top), At: 0}, {Color: s.Hex(bottom), At: 1},
	}}
}

func glow(c s.Color) ui.LinearGradient {
	return ui.LinearGradient{Angle: 225, Oklab: true, Stops: []ui.GradientStop{
		{Color: c, At: 0}, {Color: c.Alpha(0), At: 0.55},
	}}
}

var (
	darkColors  = buildColors(true)
	lightColors = buildColors(false)
	darkTheme   = buildTheme(true, darkColors)
	lightTheme  = buildTheme(false, lightColors)
)

// 自适应颜色令牌与可复用样式包：绘制时随当前窗口主题自动解析，无需在视图中层层传递 Colors。
var (
	ColorCard           = s.LightDark(lightColors.Card, darkColors.Card)
	ColorCardBorder     = s.LightDark(lightColors.CardBorder, darkColors.CardBorder)
	ColorCardShadow     = s.LightDark(lightColors.CardShadow, darkColors.CardShadow)
	ColorHairline       = s.LightDark(lightColors.Hairline, darkColors.Hairline)
	ColorHover          = s.LightDark(lightColors.Hover, darkColors.Hover)
	ColorSelected       = s.LightDark(lightColors.Selected, darkColors.Selected)
	ColorSelectedShadow = s.LightDark(lightColors.SelectedShadow, darkColors.SelectedShadow)
	ColorTextFaint      = s.LightDark(lightColors.TextFaint, darkColors.TextFaint)
	ColorChip           = s.LightDark(lightColors.Chip, darkColors.Chip)
	ColorDanger         = s.LightDark(lightColors.Danger, darkColors.Danger)
	ColorDangerSoft     = s.LightDark(lightColors.DangerSoft, darkColors.DangerSoft)
	ColorLive           = s.LightDark(lightColors.Live, darkColors.Live)
	ColorVeil           = s.LightDark(lightColors.Veil, darkColors.Veil)
	ColorScrim          = s.LightDark(lightColors.Scrim, darkColors.Scrim)
	ColorAccentSoft     = s.Palette.Accent.Alpha(0.14)

	Wash = ui.LinearGradient{Angle: 180, Oklab: true, Stops: []ui.GradientStop{
		{Color: s.LightDark(lightColors.Wash.Stops[0].Color, darkColors.Wash.Stops[0].Color), At: 0},
		{Color: s.LightDark(lightColors.Wash.Stops[1].Color, darkColors.Wash.Stops[1].Color), At: 1},
	}}
	WashTranslucent = ui.LinearGradient{Angle: 180, Oklab: true, Stops: []ui.GradientStop{
		{Color: s.LightDark(lightColors.Wash.Stops[0].Color.Alpha(0.9), darkColors.Wash.Stops[0].Color.Alpha(0.9)), At: 0},
		{Color: s.LightDark(lightColors.Wash.Stops[1].Color.Alpha(0.9), darkColors.Wash.Stops[1].Color.Alpha(0.9)), At: 1},
	}}
	Glow = ui.LinearGradient{Angle: 225, Oklab: true, Stops: []ui.GradientStop{
		{Color: s.LightDark(lightColors.Glow.Stops[0].Color, darkColors.Glow.Stops[0].Color), At: 0},
		{Color: s.LightDark(lightColors.Glow.Stops[1].Color, darkColors.Glow.Stops[1].Color), At: 0.55},
	}}

	// CardStyle 让元素像卡片一样浮起：细边加两层阴影，一层贴近、一层散开。
	CardStyle = Raised(RadiusCard)
	// RowCardStyle 用于中等圆角面板或卡片容器。
	RowCardStyle = s.Of(s.Radius(RadiusRow), s.Background(ColorHover), s.BorderWidth(1), s.BorderColor(ColorHairline))
	// IconButtonStyle 用于工具栏 28x28 图标按钮。
	IconButtonStyle = s.Of(
		s.Width(28), s.Height(28),
		s.Align(s.Center), s.Justify(s.Center),
		s.Radius(RadiusRow), s.NoShrink(true),
		s.Hover(s.Background(ColorHover)),
	)
	TextMutedStyle   = s.TextColor(s.Palette.TextMuted)
	TextFaintStyle   = s.TextColor(ColorTextFaint)
	TextSmallStyle   = s.FontSize(TextSmall)
	TextHeadingStyle = s.Of(s.FontSize(TextHeading), s.FontWeight(s.Semibold))
)

// Raised 返回带细边和两层柔和阴影的浮起卡片样式属性包。
func Raised(radius float32) s.Attr {
	return s.Of(
		s.Radius(radius),
		s.Background(ColorCard),
		s.BorderWidth(1),
		s.BorderColor(ColorCardBorder),
		s.Shadow(
			s.BoxShadow{Y: 1, Blur: 2, Color: ColorCardShadow},
			s.BoxShadow{Y: 8, Blur: 24, Spread: -8, Color: ColorCardShadow},
		),
	)
}

// Of 返回指定外观的界面颜色（只读预计算值，零每帧分配）。
func Of(dark bool) Colors {
	if dark {
		return darkColors
	}
	return lightColors
}

func buildColors(dark bool) Colors {
	if dark {
		return Colors{
			Dark:           true,
			Wash:           wash("#0E1018", "#12141C"),
			Glow:           glow(s.RGBA(108, 99, 255, 0.24)),
			Card:           s.Hex("#181B24"),
			CardBorder:     s.RGBA(255, 255, 255, 0.07),
			CardShadow:     s.RGBA(0, 0, 0, 0.45),
			Hairline:       s.RGBA(255, 255, 255, 0.07),
			Hover:          s.RGBA(255, 255, 255, 0.05),
			Selected:       s.RGBA(255, 255, 255, 0.09),
			SelectedShadow: s.RGBA(0, 0, 0, 0.3),
			TextFaint:      s.Hex("#737888"),
			Chip:           s.RGBA(255, 255, 255, 0.07),
			Danger:         s.Hex("#FF6B6F"),
			DangerSoft:     s.RGBA(255, 107, 111, 0.14),
			Live:           s.Hex("#3DD68C"),
			Veil:           s.RGBA(14, 16, 24, 0.45),
			Scrim:          s.RGBA(0, 0, 0, 0.38),
		}
	}
	return Colors{
		Wash:           wash("#ECEFF6", "#F4F5F9"),
		Glow:           glow(s.RGBA(122, 138, 255, 0.22)),
		Card:           s.Hex("#FFFFFF"),
		CardBorder:     s.RGBA(16, 20, 40, 0.07),
		CardShadow:     s.RGBA(20, 24, 60, 0.08),
		Hairline:       s.RGBA(16, 20, 40, 0.07),
		Hover:          s.RGBA(16, 20, 40, 0.045),
		Selected:       s.Hex("#FFFFFF"),
		SelectedShadow: s.RGBA(20, 24, 60, 0.10),
		TextFaint:      s.Hex("#8E92A2"),
		Chip:           s.RGBA(16, 20, 40, 0.05),
		Danger:         s.Hex("#C22A30"),
		DangerSoft:     s.RGBA(217, 58, 63, 0.09),
		Live:           s.Hex("#1F9D5C"),
		Veil:           s.RGBA(255, 255, 255, 0.42),
		Scrim:          s.RGBA(20, 24, 50, 0.18),
	}
}

// Theme 返回 MyGo 控件使用的主题副本。
func Theme(dark bool) *ui.Theme {
	var copyTheme ui.Theme
	if dark {
		copyTheme = darkTheme
	} else {
		copyTheme = lightTheme
	}
	return &copyTheme
}

func buildTheme(dark bool, colors Colors) ui.Theme {
	var t *ui.Theme
	if dark {
		t = ui.DarkTheme()
		t.Background = s.Hex("#12141C")
		t.Surface = s.Hex("#232733")
		t.SurfaceHover = s.Hex("#2B303D")
		t.SurfacePressed = s.Hex("#333847")
		t.Border = s.RGBA(255, 255, 255, 0.10)
		t.Text = s.Hex("#E8EAF0")
		t.TextMuted = s.Hex("#9CA1B2")
		t.Accent = s.Hex("#7C8CFF")
		t.AccentHover = s.Hex("#909EFF")
		t.AccentPressed = s.Hex("#6A7BF2")
		t.AccentText = s.Hex("#0E1018")
		t.Selection = s.Hex("#2E3A7A")
		t.Warning = s.Hex("#F5B544")
		t.Scrollbar = s.RGBA(255, 255, 255, 0.2)
	} else {
		t = ui.LightTheme()
		t.Background = s.Hex("#F4F5F9")
		t.Surface = s.Hex("#FFFFFF")
		t.SurfaceHover = s.Hex("#F6F7FA")
		t.SurfacePressed = s.Hex("#EDEFF4")
		t.Border = s.RGBA(16, 20, 40, 0.12)
		t.Text = s.Hex("#1B1D24")
		t.TextMuted = s.Hex("#5F6373")
		t.Accent = s.Hex("#4361EE")
		t.AccentHover = s.Hex("#3752DC")
		t.AccentPressed = s.Hex("#2E47C8")
		t.AccentText = s.Hex("#FFFFFF")
		t.Selection = s.Hex("#D4DCFF")
		t.Warning = s.Hex("#B7791F")
		t.Scrollbar = s.RGBA(16, 20, 40, 0.22)
	}
	t.Danger = colors.Danger
	t.Success = colors.Live
	t.Focus = t.Accent
	t.InactiveAccent = t.Accent
	t.Radius = RadiusRow
	t.FontSize = TextBody
	return *t
}

// Terminal 返回终端配色。终端的底就是卡片的底，所以终端和卡片是一个整体。
// 16 色都按卡片底色校验过对比度（见 tokens_test.go）。
func Terminal(dark bool) *terminal.Theme {
	colors := Of(dark)
	t := Theme(dark)
	theme := &terminal.Theme{
		Foreground: t.Text,
		Background: colors.Card,
		Cursor:     t.Accent,
		CursorText: colors.Card,
		Selection:  t.Selection,
	}
	if dark {
		theme.Palette = hexes(
			"#3A3F4E", "#FF7A7E", "#4FD69A", "#F5C35B", "#7C9BFF", "#C792FF", "#4CD3E8", "#C9CDD8",
			"#6B7182", "#FF9A9D", "#74E4B0", "#FFD47E", "#9DB4FF", "#D8AEFF", "#7FE2F0", "#F4F5F8",
		)
	} else {
		theme.Palette = hexes(
			"#1B1D24", "#D12F35", "#14834B", "#9A6200", "#2F55D4", "#8E3CCB", "#0A7C93", "#5F6373",
			"#454956", "#B8252B", "#0F6E3F", "#7E5000", "#2545B3", "#7631AB", "#086679", "#3F4250",
		)
	}
	return theme
}

func hexes(values ...string) (palette [16]s.Color) {
	for i, v := range values {
		palette[i] = s.Hex(v)
	}
	return palette
}

// FontTerminal 优先使用用户已安装的 Nerd Font，提示符图标才能正常显示，
// 最后回退到应用自带的 JetBrains Mono。
const FontTerminal = "JetBrainsMono Nerd Font Mono, JetBrainsMono Nerd Font, Hack Nerd Font Mono, MesloLGS NF, JetBrains Mono"

//go:embed fonts/JetBrainsMono.ttf
var jetBrainsMono []byte

var fontsOnce sync.Once

// RegisterFonts 注册应用自带的字体，可重复调用。
func RegisterFonts() {
	fontsOnce.Do(func() {
		ui.RegisterFont(jetBrainsMono, "JetBrains Mono")
	})
}

// TerminalFontWith 根据指定的字体族、字号和行高生成终端字体配置。
// 未指定（零值）的参数使用规范默认值。
func TerminalFontWith(family string, size, lineHeight float32) terminal.Font {
	if family == "" {
		family = FontTerminal
	}
	if size <= 0 {
		size = 13
	}
	if lineHeight <= 0 {
		lineHeight = 1.15
	}
	return terminal.Font{Family: family, Size: size, LineHeight: lineHeight}
}

// TerminalFont 返回终端字体设置。
func TerminalFont() terminal.Font {
	return TerminalFontWith("", 13, 1.15)
}

//go:embed icons/*.svg
var iconFiles embed.FS

var icons = func() map[string]*ui.SVG {
	m := make(map[string]*ui.SVG)
	entries, err := fs.ReadDir(iconFiles, "icons")
	if err != nil {
		panic(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".svg") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".svg")
		data, err := iconFiles.ReadFile("icons/" + e.Name())
		if err != nil {
			panic(err)
		}
		m[name] = ui.MustParseSVG(data)
	}
	return m
}()

// Icon 按名称返回预加载的 Lucide 图标（只读无锁）。名称写错属于编程错误，会直接 panic。
func Icon(name string) *ui.SVG {
	svg, ok := icons[name]
	if !ok {
		panic("unknown icon: " + name)
	}
	return svg
}
