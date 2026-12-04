package tarutils

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/myml/linglong-tools/v2/internal/safepath"
)

// Limits 限制解压签名 tar 时消耗的资源，防止解压炸弹耗尽磁盘或 inode。
// 零值表示对应维度不限制。
type Limits struct {
	MaxEntries   int   // 最多条目数
	MaxFileSize  int64 // 单个文件最大字节数
	MaxTotalSize int64 // 所有文件总字节数
}

// DefaultLimits 是签名 tar 的默认限制。签名内容通常只有几十个很小的哈希文件，
// 这些上限对合法产物有充足余量。
var DefaultLimits = Limits{
	MaxEntries:   10000,
	MaxFileSize:  1 << 30, // 1 GiB
	MaxTotalSize: 4 << 30, // 4 GiB
}

func appendFileToTar(root, file string, tw *tar.Writer) error {
	info, err := os.Stat(file)
	if err != nil {
		return fmt.Errorf("stat failed: %w", err)
	}
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return fmt.Errorf("create tar header failed: %w", err)
	}
	hdr.Name, err = filepath.Rel(root, file)
	if err != nil {
		return fmt.Errorf("rel path failed: %w", err)
	}
	hdr.Name = "./" + hdr.Name
	err = tw.WriteHeader(hdr)
	if err != nil {
		return fmt.Errorf("write header failed: %w", err)
	}
	if info.IsDir() {
		return nil
	}
	input, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("open failed: %w", err)
	}
	defer func() { _ = input.Close() }()
	_, err = io.Copy(tw, input)
	if err != nil {
		return fmt.Errorf("copy failed: %w", err)
	}
	return nil
}

// 创建简单tar，用于打包签名
func CreateTar(w io.Writer, dir string) error {
	tw := tar.NewWriter(w)
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if dir == path {
			return nil
		}
		return appendFileToTar(dir, path, tw)
	})
	if err != nil {
		_ = tw.Close()
		return fmt.Errorf("walk directory: %w", err)
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("close tar writer: %w", err)
	}
	return nil
}

// ExtractTar 解压签名用的简单 tar 到 outputDir，使用 DefaultLimits。
func ExtractTar(r io.Reader, outputDir string) error {
	return ExtractTarWithLimits(r, outputDir, DefaultLimits)
}

// ExtractTarWithLimits 解压签名用的简单 tar 到 outputDir。
//
// 所有条目路径都会先做局部性校验（拒绝绝对路径与 ".."），并且只在 outputDir
// 内部解析；条目一律以 O_EXCL|O_NOFOLLOW 创建，不会覆盖或跟随已有文件。
func ExtractTarWithLimits(r io.Reader, outputDir string, limits Limits) error {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}

	root, err := safepath.Open(outputDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	return ExtractTarTo(root.File(), r, limits)
}

// ExtractTarTo 与 ExtractTar 相同，但写入一个已打开的目录句柄。
//
// 调用方可以用这种方式把解压结果限制在“安全解析后的目录”里：句柄通过
// safepath 的 MkdirAll 获得时，其解析过程中跟随的符号链接已被确认位于根内。
func ExtractTarTo(dir *os.File, r io.Reader, limits Limits) error {
	tarReader := tar.NewReader(r)

	var entries int
	var total int64

	for {
		header, err := tarReader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}

			return fmt.Errorf("read tar header: %w", err)
		}

		name, err := validateEntry(header)
		if err != nil {
			return err
		}

		entries++
		if limits.MaxEntries > 0 && entries > limits.MaxEntries {
			return fmt.Errorf("tar contains more than %d entries", limits.MaxEntries)
		}

		if header.Typeflag == tar.TypeDir {
			h, err := safepath.MkdirAll(dir, name, 0o755)
			if err != nil {
				return fmt.Errorf("create dir %q: %w", header.Name, err)
			}
			_ = h.Close()
			continue
		}

		if limits.MaxFileSize > 0 && header.Size > limits.MaxFileSize {
			return fmt.Errorf("tar entry %q is too large: %d bytes", header.Name, header.Size)
		}
		total += header.Size
		if limits.MaxTotalSize > 0 && total > limits.MaxTotalSize {
			return fmt.Errorf("tar content is too large: more than %d bytes", limits.MaxTotalSize)
		}

		if err := extractFile(dir, name, tarReader); err != nil {
			return err
		}
	}
}

// validateEntry 校验 tar 条目，返回清理后的相对路径。
func validateEntry(header *tar.Header) (string, error) {
	if header.Name == "" {
		return "", errors.New("tar entry has empty name")
	}
	// 只接受普通文件和目录：符号链接、硬链接、设备、FIFO 等一律拒绝。
	switch header.Typeflag {
	case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
	default:
		return "", fmt.Errorf("unsupported tar entry type %d for %q", header.Typeflag, header.Name)
	}

	name := path.Clean(filepath.ToSlash(header.Name))
	if err := safepath.ValidateRel(name); err != nil {
		return "", fmt.Errorf("invalid tar entry %q: %w", header.Name, err)
	}

	return name, nil
}

// extractFile 在 dir 句柄下的 name 位置创建一个新文件并写入内容。
func extractFile(dir *os.File, name string, r io.Reader) error {
	parent, base := path.Split(name)

	target := dir
	if parent = strings.TrimSuffix(parent, "/"); parent != "" {
		h, err := safepath.MkdirAll(dir, parent, 0o755)
		if err != nil {
			return fmt.Errorf("create parent dir for %q: %w", name, err)
		}
		defer func() { _ = h.Close() }()

		target = h
	}

	f, err := safepath.Create(target, base, 0o644)
	if err != nil {
		return fmt.Errorf("create file %q: %w", name, err)
	}

	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return fmt.Errorf("write file %q: %w", name, err)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("close file %q: %w", name, err)
	}

	return nil
}

// 使用tar命令行创建标准的tar.gz文件，支持硬链接、软链接等情况
func CreateTarStream(dir string) (io.ReadCloser, error) {
	r, w := io.Pipe()
	var stderrBuff bytes.Buffer
	cmd := exec.Command("tar", "-czvf", "-", "-C", dir, ".")
	cmd.Stdout = w
	cmd.Stderr = &stderrBuff
	go func() {
		err := cmd.Run()
		if err != nil {
			r.CloseWithError(fmt.Errorf("CreateTarCommand: tar command failed: %w\n%s", err, stderrBuff.String()))
		}
		_ = w.Close()
	}()
	return r, nil
}
