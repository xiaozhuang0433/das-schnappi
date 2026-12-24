// Package web 把控制台的前端构建产物（dist/）编进二进制，服务端不必依赖外部文件就能提供页面。
package web

import (
	"embed"
	"io/fs"
)

// dist 是 `npm --prefix web run build` 的产物。
// 仓库里只保留一个占位文件，保证没有构建过前端时也能编译（此时服务端对页面请求返回 503 与构建指引）。
//
//go:embed all:dist
var dist embed.FS

// Dist 返回前端构建产物；其中的路径从 dist 目录内部算起（入口页是 index.html）。
func Dist() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}
