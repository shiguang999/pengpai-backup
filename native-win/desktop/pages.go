//go:build windows

package main

import (
	"fmt"
	"html"
)

// The shell only ever shows these tiny built-in pages while the real,
// backend-served management UI is starting or unavailable.  They are plain
// HTML with no external resources so they render instantly in WebView2.

const pageStyle = `
  :root { color-scheme: light; }
  * { box-sizing: border-box; }
  html, body { height: 100%; margin: 0; }
  body {
    font-family: "Microsoft YaHei UI", "Segoe UI", "PingFang SC", sans-serif;
    background: linear-gradient(160deg, #f4f7fb 0%, #e9eff8 55%, #e3ebf6 100%);
    color: #1f2a3d; display: flex; align-items: center; justify-content: center;
    -webkit-user-select: none; user-select: none;
  }
  .card {
    width: min(680px, calc(100vw - 64px));
    background: rgba(255,255,255,.92);
    border: 1px solid rgba(31,42,61,.08);
    border-radius: 20px;
    box-shadow: 0 24px 60px rgba(31,42,61,.12), 0 2px 8px rgba(31,42,61,.05);
    padding: 44px 48px 40px;
  }
  .brand { display: flex; align-items: center; gap: 12px; margin-bottom: 26px; }
  .mark {
    width: 42px; height: 42px; border-radius: 12px;
    background: linear-gradient(135deg, #2f6fed, #1b4fd1);
    color: #fff; display: flex; align-items: center; justify-content: center;
    font-size: 22px; font-weight: 700; box-shadow: 0 6px 16px rgba(47,111,237,.35);
  }
  .brand-name { font-size: 17px; font-weight: 700; letter-spacing: .5px; }
  .brand-sub { font-size: 12px; color: #7a869a; margin-top: 2px; }
  h1 { font-size: 26px; margin: 0 0 12px; letter-spacing: .3px; }
  p { font-size: 14px; line-height: 1.75; color: #5a667a; margin: 0; }
  .detail {
    margin-top: 18px; padding: 14px 16px; border-radius: 12px;
    background: #f3f6fb; border: 1px solid #e4eaf3;
    font-size: 13px; line-height: 1.65; color: #3d4b61;
    white-space: pre-wrap; word-break: break-word;
    -webkit-user-select: text; user-select: text;
  }
  .detail.err { background: #fef4f2; border-color: #f7d9d3; color: #8a2f20; }
  .url {
    margin-top: 18px; padding: 12px 14px; border-radius: 10px;
    background: #eef3fd; border: 1px solid #d7e3fb; color: #1b4fd1;
    font-family: "Cascadia Mono", Consolas, monospace; font-size: 12.5px;
    word-break: break-all; -webkit-user-select: text; user-select: text;
  }
  .hint { margin-top: 22px; font-size: 12.5px; color: #8a94a6; line-height: 1.7; }
  .spinner {
    width: 22px; height: 22px; margin-top: 26px; border-radius: 50%;
    border: 3px solid #dbe4f3; border-top-color: #2f6fed;
    animation: spin .9s linear infinite;
  }
  @keyframes spin { to { transform: rotate(360deg); } }
  .badge {
    display: inline-flex; align-items: center; gap: 7px; margin-bottom: 18px;
    padding: 5px 11px; border-radius: 999px; font-size: 12px; font-weight: 600;
    background: #fdeeee; color: #b23a2a; border: 1px solid #f6d5d0;
  }
  .badge .dot { width: 7px; height: 7px; border-radius: 50%; background: #d64533; }
  @media (prefers-color-scheme: dark) {
    body { background: linear-gradient(160deg, #141a26 0%, #182131 55%, #1b2638 100%); color: #e8eef8; }
    .card { background: rgba(27,36,52,.94); border-color: rgba(255,255,255,.08); box-shadow: 0 24px 60px rgba(0,0,0,.4); }
    .brand-sub, .hint { color: #8d9bb0; }
    p { color: #aab7ca; }
    .detail { background: #222d40; border-color: #2d3b52; color: #c5d0e0; }
    .detail.err { background: #35211e; border-color: #57302a; color: #ffb4a6; }
    .url { background: #1d2c4a; border-color: #2b4270; color: #9dbdff; }
    .spinner { border-color: #2c3b55; border-top-color: #6f9bff; }
  }
`

func pageShell(title, body string) string {
	return "<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">" +
		"<title>" + html.EscapeString(title) + "</title><style>" + pageStyle + "</style></head><body>" +
		"<main class=\"card\">" +
		"<div class=\"brand\"><div class=\"mark\">澎</div><div><div class=\"brand-name\">澎湃备份</div>" +
		"<div class=\"brand-sub\">本机备份管理</div></div></div>" + body + "</main></body></html>"
}

// loadingPageHTML is shown while the backend starts or restarts.
func loadingPageHTML(title, detail string) string {
	body := "<h1>" + html.EscapeString(title) + "</h1>"
	if detail != "" {
		body += "<p>" + html.EscapeString(detail) + "</p>"
	} else {
		body += "<p>正在准备本机管理界面，请稍候…</p>"
	}
	body += "<div class=\"spinner\" aria-label=\"加载中\"></div>"
	body += "<div class=\"hint\">后台服务就绪后会自动进入管理界面。启动通常只需几秒；若长时间没有响应，可右键单击系统托盘图标并选择“重启后台服务”。</div>"
	return pageShell("澎湃备份 · "+title, body)
}

// errorPageHTML is shown when the backend is stopped for good (crash or
// repeated startup failure).  It deliberately stays fully local.
func errorPageHTML(message, url, dataDir string) string {
	body := "<div class=\"badge\"><span class=\"dot\"></span>后台服务未运行</div>"
	body += "<h1>管理界面暂时不可用</h1>"
	body += "<p>本机后台服务已停止。你可以右键单击系统托盘图标，选择“重启后台服务”重新启动。</p>"
	if message != "" {
		body += "<div class=\"detail err\">" + html.EscapeString(message) + "</div>"
	}
	if url != "" {
		body += "<div class=\"url\">" + html.EscapeString(url) + "</div>"
	}
	if dataDir != "" {
		body += "<div class=\"hint\">诊断日志：<br>" + html.EscapeString(dataDir) + "\\desktop-shell.log<br>" +
			html.EscapeString(dataDir) + "\\desktop-backend.out.log</div>"
	}
	return pageShell("澎湃备份 · 后台服务未运行", body)
}

// fallbackText builds the diagnostic text painted natively when WebView2 is
// unavailable (no browser control, so no HTML).
func fallbackText(webErr error, status BackendStatus) string {
	msg := "内置浏览器 (WebView2) 无法启动，管理界面不能嵌入显示。\n\n"
	if webErr != nil {
		msg += "诊断信息：\n" + webErr.Error() + "\n\n"
	}
	if status.HasRuntime && status.Runtime.URL != "" {
		msg += "后台服务地址（可复制到系统浏览器打开）：\n" + status.Runtime.URL + "\n\n"
	} else {
		msg += "后台服务状态：" + status.Message + "\n\n"
	}
	msg += "请确认已安装 Microsoft Edge WebView2 Runtime。\n" +
		"也可以右键单击系统托盘图标，选择“打开 Web 管理”在系统浏览器中访问。"
	return msg
}

var _ = fmt.Sprintf
