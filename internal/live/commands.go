package live

import (
	"strings"
	"unicode"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

// ParseCommand matches whole utterances only. An empty, matched action is a
// stop, so it never reaches either the desktop action endpoint or the model.
func ParseCommand(text string) (action contract.DesktopAction, sayText, hudKind string, matched bool) {
	text = strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) {
			return ' '
		}
		return unicode.ToLower(r)
	}, text)
	var key string
	switch strings.Join(strings.Fields(text), "") {
	case "停", "停一下", "停止", "别动", "暂停", "stop", "wait", "holdon":
		return action, "已暂停", "clear", true
	case "往下滚", "往下滑", "向下滚", "向下滑", "翻页", "下一页", "scrolldown", "pagedown":
		return contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: 5}, "向下滚动", "scroll", true
	case "往上滚", "往上滑", "向上滚", "向上滑", "上一页", "scrollup", "pageup":
		return contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: -5}, "向上滚动", "scroll", true
	case "返回", "后退", "返回上一页", "goback", "back":
		key, sayText = "alt+Left", "返回上一页"
	case "前进", "goforward":
		key, sayText = "alt+Right", "前进"
	case "刷新", "重新加载", "refresh", "reload":
		key, sayText = "F5", "刷新页面"
	case "回车", "确认", "按回车", "pressenter", "enter":
		key, sayText = "Return", "按回车"
	case "退出", "取消", "按esc", "escape":
		key, sayText = "Escape", "取消"
	case "关闭标签", "关闭当前标签", "closetab":
		key, sayText = "ctrl+w", "关闭当前标签"
	case "新建标签", "开个新标签", "newtab":
		key, sayText = "ctrl+t", "新建标签"
	default:
		return action, "", "", false
	}
	return contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{key}}, sayText, "cursor", true
}
