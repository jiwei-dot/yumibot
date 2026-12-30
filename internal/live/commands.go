package live

import (
	"strings"
	"unicode"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

// ParseCommand matches whole utterances only. An empty, matched action is a
// stop, so it never reaches either the desktop action endpoint or the model.
func ParseCommand(text string) (action contract.DesktopAction, label, hudKind string, matched bool) {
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
	case "打开浏览器", "打开谷歌浏览器", "打开chrome", "启动浏览器", "openbrowser", "openchrome", "launchbrowser", "launchchrome":
		return contract.DesktopAction{Kind: contract.DesktopOpenApp, App: "browser"}, "打开浏览器", "cursor", true
	case "打开终端", "打开命令行", "openterminal", "launchterminal":
		return contract.DesktopAction{Kind: contract.DesktopOpenApp, App: "terminal"}, "打开终端", "cursor", true
	case "打开文件管理器", "打开文件夹", "openfiles", "openfilemanager":
		return contract.DesktopAction{Kind: contract.DesktopOpenApp, App: "file_manager"}, "打开文件管理器", "cursor", true
	case "往下滚", "往下滑", "向下滚", "向下滑", "翻页", "下一页", "scrolldown", "pagedown":
		return contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: 5}, "向下滚动", "scroll", true
	case "往上滚", "往上滑", "向上滚", "向上滑", "上一页", "scrollup", "pageup":
		return contract.DesktopAction{Kind: contract.DesktopScroll, DeltaY: -5}, "向上滚动", "scroll", true
	case "返回", "后退", "返回上一页", "goback", "back":
		key, label = "alt+Left", "返回上一页"
	case "前进", "goforward":
		key, label = "alt+Right", "前进"
	case "刷新", "重新加载", "refresh", "reload":
		key, label = "F5", "刷新页面"
	case "回车", "按回车", "pressenter", "enter":
		key, label = "Return", "按回车"
	case "退出", "取消", "按esc", "esc", "escape":
		key, label = "Escape", "取消"
	case "关闭标签", "关闭当前标签", "closetab":
		key, label = "ctrl+w", "关闭当前标签"
	case "新建标签", "开个新标签", "newtab":
		key, label = "ctrl+t", "新建标签"
	default:
		return action, "", "", false
	}
	return contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{key}}, label, "cursor", true
}

// ParseConfirmation matches standalone spoken or typed yes/no responses for a
// pending confirmation. It must run before ParseCommand so "取消" resolves the
// confirmation instead of sending Escape to the desktop.
func ParseConfirmation(text string) (approved bool, matched bool) {
	// Allow surrounding transcript punctuation without joining fragments into consent.
	cleaned := strings.TrimFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r)
	})
	switch strings.ToLower(cleaned) {
	case "确认", "确定", "好", "好的", "可以", "继续", "行", "是", "是的", "确认发送", "确认删除", "确认支付", "确认执行", "yes", "ok", "okay", "confirm", "proceed", "approve":
		return true, true
	case "取消", "不要", "算了", "不用", "不行", "不", "不是", "停止", "cancel", "no", "stop", "abort", "reject":
		return false, true
	default:
		return false, false
	}
}
