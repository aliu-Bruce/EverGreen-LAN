package transfer

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// ZipFolder 应保留相对结构、跳过符号链接,产物能被 archive/zip 正常读回。
func TestZipFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "我的存档")
	if err := os.MkdirAll(filepath.Join(dir, "子目录"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "子目录", "b.bin"), []byte{1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	// 符号链接应被跳过(Windows 上创建可能失败,失败则不验这一项)。
	_ = os.Symlink(filepath.Join(dir, "a.txt"), filepath.Join(dir, "link.txt"))

	out := filepath.Join(root, "out.zip")
	if err := ZipFolder(dir, out); err != nil {
		t.Fatalf("ZipFolder: %v", err)
	}
	r, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	names := map[string]bool{}
	for _, f := range r.File {
		names[f.Name] = true
	}
	for _, want := range []string{"我的存档/a.txt", "我的存档/子目录/", "我的存档/子目录/b.bin"} {
		if !names[want] {
			t.Errorf("missing entry %q, got %v", want, names)
		}
	}
	if names["我的存档/link.txt"] {
		t.Errorf("symlink was packed: %v", names)
	}
}
