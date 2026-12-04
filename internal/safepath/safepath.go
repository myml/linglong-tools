// Package safepath 提供在不可信目录树内安全读写路径的辅助函数。
//
// UAB 解压出来的目录树完全由攻击者控制，其中可以包含指向任意位置的符号链接。
// 直接使用 filepath.Join 拼接路径，或在这样的树上调用 os.MkdirAll / os.Create，
// 都会跟随这些链接，把文件写到预期目录之外（CWE-22 / CWE-59）。
//
// 本包基于 github.com/cyphar/filepath-securejoin 的句柄 API（Linux 上由
// openat2(RESOLVE_IN_ROOT) 实现），保证所有解析结果都落在给定的根目录内：
// 根目录内部的符号链接照常工作（例如 entries -> ../../files），指向根目录之外的
// 链接则直接返回错误，不会产生任何写入。
package safepath

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	securejoin "github.com/cyphar/filepath-securejoin"
	"golang.org/x/sys/unix"
)

// componentRe 匹配 linglong 层标识（id / module）允许的字符。
// 层标识会被直接用作目录名，因此不允许分隔符、"."、".." 等会改变层级的取值。
var componentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidateComponent 校验 id、module 这类会被用作单层目录名的字段。
func ValidateComponent(name string) error {
	if !componentRe.MatchString(name) {
		return fmt.Errorf("invalid path component %q", name)
	}
	return nil
}

// ValidateRel 校验一个相对路径是否可以安全地拼接到根目录下。
// 拒绝空路径、绝对路径、包含 ".." 的路径（含 Windows 分隔符）。
func ValidateRel(rel string) error {
	if rel == "" || rel == "." {
		return fmt.Errorf("empty path")
	}
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("invalid path %q", rel)
	}
	return nil
}

// Dir 是一个已打开的根目录，所有操作都相对于它解析。
type Dir struct {
	f *os.File
}

// Open 打开 dir 作为根目录。调用方负责 Close。
func Open(dir string) (*Dir, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open root %s: %w", dir, err)
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat root %s: %w", dir, err)
	}
	if !info.IsDir() {
		_ = f.Close()
		return nil, fmt.Errorf("root %s is not a directory", dir)
	}

	return &Dir{f: f}, nil
}

// FromFile 用已打开的目录句柄构造 Dir，不接管 f 的所有权。
func FromFile(f *os.File) *Dir {
	return &Dir{f: f}
}

// File 返回底层目录句柄。
func (d *Dir) File() *os.File {
	return d.f
}

// Close 关闭根目录句柄。
func (d *Dir) Close() error {
	return d.f.Close()
}

// MkdirAll 在根目录内创建 rel，返回最终目录的句柄，调用方负责 Close。
//
// 中间组件中的符号链接会按“根目录即 /”的语义解析：指向根目录内部的链接
// （如 entries -> ../../files）正常工作，指向根目录之外或悬空的链接返回错误。
func (d *Dir) MkdirAll(rel string, perm os.FileMode) (*os.File, error) {
	return MkdirAll(d.f, rel, perm)
}

// MkdirAll 与 Dir.MkdirAll 相同，但直接接受目录句柄。
func MkdirAll(dir *os.File, rel string, perm os.FileMode) (*os.File, error) {
	if err := ValidateRel(rel); err != nil {
		return nil, err
	}

	h, err := securejoin.MkdirAllHandle(dir, filepath.ToSlash(rel), int(perm.Perm()))
	if err != nil {
		return nil, fmt.Errorf("mkdir %s in root: %w", rel, err)
	}

	return h, nil
}

// Create 在目录句柄 dir 内创建名为 name 的新文件。
// name 必须是单个路径组件；始终使用 O_EXCL|O_NOFOLLOW，不会覆盖已有文件，
// 也不会跟随最后一段上的符号链接。
func Create(dir *os.File, name string, perm os.FileMode) (*os.File, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}

	fd, err := unix.Openat(int(dir.Fd()), name,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC,
		uint32(perm.Perm()))
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}

	return os.NewFile(uintptr(fd), name), nil
}

// OpenDir 打开 dir 下名为 name 的子目录。name 必须是单个路径组件，
// 且不会跟随最后一段上的符号链接。
func OpenDir(dir *os.File, name string) (*os.File, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}

	fd, err := unix.Openat(int(dir.Fd()), name,
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}

	return os.NewFile(uintptr(fd), name), nil
}

// OpenFile 以只读方式打开 dir 下名为 name 的文件。name 必须是单个路径组件，
// 且不会跟随最后一段上的符号链接。
func OpenFile(dir *os.File, name string) (*os.File, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}

	fd, err := unix.Openat(int(dir.Fd()), name,
		unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}

	return os.NewFile(uintptr(fd), name), nil
}

// validateName 校验单个路径组件，拒绝空名与分隔符。
func validateName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid file name %q", name)
	}

	return nil
}
