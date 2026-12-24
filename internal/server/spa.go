package server

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const (
	// indexFile 是单页应用的入口页。
	indexFile = "index.html"
	// assetsDir 下的文件名带内容哈希，内容一变文件名就变。
	assetsDir = "assets/"
)

// noWebPage 是没有构建前端时对页面请求的回应。
const noWebPage = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <title>控制台尚未构建</title>
</head>
<body style="font-family: system-ui, sans-serif; max-width: 40em; margin: 15vh auto; padding: 0 1.5em; line-height: 1.8; color: #1e293b;">
  <h1 style="font-size: 1.25rem;">控制台尚未构建</h1>
  <p>这个程序里没有打进控制台页面。在仓库根目录执行下面的命令后重新编译：</p>
  <pre style="background: #f1f5f9; padding: 0.75em 1em; border-radius: 0.5em; overflow-x: auto;"><code>npm --prefix web run build
go build -o bin/schnappi ./cmd/schnappi</code></pre>
  <p style="color: #64748b; font-size: 0.875em;">管理接口不受影响：<code>GET /api/health</code></p>
</body>
</html>
`

// spaHandler 提供控制台（单页应用）的静态资源：文件存在就返回文件，
// 其余地址（前端路由的路径）回落到入口页。页面只响应 GET 和 HEAD。
func spaHandler(web fs.FS) http.Handler {
	servePage := http.HandlerFunc(serveNoWeb)
	if web != nil {
		if index, err := fs.ReadFile(web, indexFile); err == nil {
			servePage = fileHandler(web, index)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			// 这条规则不限方法，所以还没实现的数据面接口（POST /v1/…）会先落到这里：
			// 回 JSON 而不是入口页，免得调用方把一段 HTML 当成接口响应
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, http.StatusMethodNotAllowed, errorBody{Message: "不支持的请求方法: " + r.Method + " " + r.URL.Path})
			return
		}
		servePage.ServeHTTP(w, r)
	})
}

// fileHandler 用入口页内容 index 和静态文件 web 回应页面请求。
func fileHandler(web fs.FS, index []byte) http.HandlerFunc {
	files := http.FileServerFS(web)
	serveIndex := func(w http.ResponseWriter) {
		// 入口页不能缓存，否则升级后浏览器还会按旧入口页去请求已经不存在的资源
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(index)
	}

	return func(w http.ResponseWriter, r *http.Request) {
		// 嵌入文件系统里的路径不带开头的斜杠
		file := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if file == indexFile {
			serveIndex(w)
			return
		}
		if _, err := fs.Stat(web, file); err != nil {
			// 不是文件：是前端路由的地址
			serveIndex(w)
			return
		}
		if strings.HasPrefix(file, assetsDir) {
			// 文件名带内容哈希，可以放心长期缓存
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	}
}

func serveNoWeb(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(noWebPage))
}
