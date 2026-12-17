//go:build darwin || linux

package elevate

import (
	"os"
	"path/filepath"
	"strings"
)

// shellQuote 把一个参数包成 POSIX 单引号形式,交给 sh 直接使用。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// quotedCommand 拼出可执行文件加参数,每一段都是单引号字面量。
func quotedCommand(exe string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, shellQuote(exe))
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ")
}

// coreLogPath 返回提权核心的启动日志位置(系统临时目录)。
// 核心由授权工具拉起,界面拿不到它的 stderr,只能借这个文件把失败原因带回来。
// 取不到临时目录时返回空串,调用方退回丢弃输出。
//
// 路径先在本进程以 O_EXCL、0600 预建好:root 的 shell 重定向只会写这个普通
// 文件;若有人预先放了同名软链接被先删掉(粘性 /tmp 里别的用户删不掉我们的
// 文件),重定向不会跟随它写到任意位置。预建失败就退回丢弃输出,不猜路径。
func coreLogPath() string {
	dir := os.TempDir()
	if dir == "" {
		return ""
	}
	path := filepath.Join(dir, "egland-core.log")
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return ""
	}
	_ = f.Close()
	return path
}

// firstLine 取输出的首行非空内容,错误弹窗里只放一行,避免把整段日志糊给用户。
func firstLine(out []byte) string {
	msg := strings.TrimSpace(string(out))
	if msg == "" {
		return ""
	}
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	return msg
}
