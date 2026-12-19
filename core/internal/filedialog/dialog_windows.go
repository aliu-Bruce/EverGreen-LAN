//go:build windows && (amd64 || arm64)

package filedialog

import (
	"fmt"
	"syscall"
	"unsafe"
)

// OPENFILENAMEW 的 64 位布局;字段名与 Win32 对应,中间补位保持对齐。
type openFileName struct {
	structSize      uint32
	pad1            uint32
	owner           uintptr
	instance        uintptr
	filter          *uint16
	customFilter    *uint16
	maxCustomFilter uint32
	filterIndex     uint32
	file            *uint16
	maxFile         uint32
	pad2            uint32
	fileTitle       *uint16
	maxFileTitle    uint32
	pad3            uint32
	initialDir      *uint16
	title           *uint16
	flags           uint32
	fileOffset      uint16
	fileExtension   uint16
	defaultExt      *uint16
	custData        uintptr
	hook            uintptr
	templateName    *uint16
	reserved        uintptr
	reserved2       uint32
	flagsEx         uint32
}

const (
	ofnOverwritePrompt = 0x00000002
	ofnHideReadOnly    = 0x00000004
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnExplorer        = 0x00080000
)

var (
	comdlg32            = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileName = comdlg32.NewProc("GetOpenFileNameW")
	procGetSaveFileName = comdlg32.NewProc("GetSaveFileNameW")
	procCommDlgExtError = comdlg32.NewProc("CommDlgExtendedError")
	shell32             = syscall.NewLazyDLL("shell32.dll")
	procBrowseFolder    = shell32.NewProc("SHBrowseForFolderW")
	procPathFromIDList  = shell32.NewProc("SHGetPathFromIDListW")
	ole32               = syscall.NewLazyDLL("ole32.dll")
	procCoTaskMemFree   = ole32.NewProc("CoTaskMemFree")
)

const fileBufLen = 4096

func open(title string) (string, error) {
	title16, _ := syscall.UTF16PtrFromString(title)
	filter, _ := syscall.UTF16PtrFromString("所有文件\x00*.*\x00")
	buf := make([]uint16, fileBufLen)
	ofn := openFileName{
		owner:       0,
		filter:      filter,
		filterIndex: 1,
		file:        &buf[0],
		maxFile:     fileBufLen,
		title:       title16,
		flags:       ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnHideReadOnly | ofnNoChangeDir,
		structSize:  uint32(unsafe.Sizeof(openFileName{})),
	}
	ok, err := callDialog(procGetOpenFileName, &ofn)
	if err != nil || !ok {
		return "", err
	}
	return syscall.UTF16ToString(buf), nil
}

func save(title, defaultName string) (string, error) {
	title16, _ := syscall.UTF16PtrFromString(title)
	filter, _ := syscall.UTF16PtrFromString("所有文件\x00*.*\x00")
	buf := make([]uint16, fileBufLen)
	if name := syscall.StringToUTF16(defaultName); len(name) < fileBufLen && len(defaultName) > 0 {
		copy(buf, name) // 已含结尾 NUL
	}
	ofn := openFileName{
		owner:       0,
		filter:      filter,
		filterIndex: 1,
		file:        &buf[0],
		maxFile:     fileBufLen,
		title:       title16,
		flags:       ofnExplorer | ofnOverwritePrompt | ofnPathMustExist | ofnHideReadOnly | ofnNoChangeDir,
		structSize:  uint32(unsafe.Sizeof(openFileName{})),
	}
	ok, err := callDialog(procGetSaveFileName, &ofn)
	if err != nil || !ok {
		return "", err
	}
	return syscall.UTF16ToString(buf), nil
}

// BROWSEINFOW 的 64 位布局。
type browseInfo struct {
	owner       uintptr
	root        uintptr
	displayName *uint16
	title       *uint16
	flags       uint32
	callback    uintptr
	param       uintptr
	image       int32
	lparam      uintptr
}

const (
	bifReturnOnlyFsDirs = 0x00000001
	bifNewDialogStyle   = 0x00000040
)

// folder 用 SHBrowseForFolderW 让用户选目录(老式对话框但足够:只取路径)。
func folder(title string) (string, error) {
	title16, _ := syscall.UTF16PtrFromString(title)
	display := make([]uint16, 260)
	bi := browseInfo{
		displayName: &display[0],
		title:       title16,
		flags:       bifReturnOnlyFsDirs | bifNewDialogStyle,
	}
	pidl, _, _ := procBrowseFolder.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return "", nil // 用户取消
	}
	defer procCoTaskMemFree.Call(pidl)
	buf := make([]uint16, 1024)
	ok, _, _ := procPathFromIDList.Call(pidl, uintptr(unsafe.Pointer(&buf[0])))
	if ok == 0 {
		return "", fmt.Errorf("filedialog: 无法读取所选文件夹路径")
	}
	return syscall.UTF16ToString(buf), nil
}

// callDialog 调用对话框:返回 true 表示已选择,false 且 err 为 nil 表示用户取消。
func callDialog(proc *syscall.LazyProc, ofn *openFileName) (bool, error) {
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(ofn)))
	if r != 0 {
		return true, nil
	}
	code, _, _ := procCommDlgExtError.Call()
	if code == 0 {
		return false, nil // 用户取消
	}
	return false, fmt.Errorf("filedialog: 系统对话框失败(代码 0x%x)", code)
}
