package squashfs

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// SquashfsCmd 封装 unsquashfs 命令，用于解压 SquashFS 镜像。
type SquashfsCmd struct {
	// SupportOffset 表示当前 unsquashfs 是否支持 -offset 参数。
	SupportOffset bool
}

// NewSquashfsCmd 检查依赖的 unsquashfs 命令是否存在，并探测其能力。
func NewSquashfsCmd() (*SquashfsCmd, error) {
	if _, err := exec.LookPath("unsquashfs"); err != nil {
		return nil, fmt.Errorf("unsquashfs not found (install squashfs-tools): %w", err)
	}

	// 较新的 unsquashfs 支持 -offset 参数，可直接从容器内的镜像偏移解压；
	// 旧版本没有该参数，此时只能先把镜像段另存为临时文件再解压。
	help, _ := exec.Command("unsquashfs", "-help-all").CombinedOutput()
	return &SquashfsCmd{
		SupportOffset: strings.Contains(string(help), "-offset") ||
			strings.Contains(string(help), "-o[ffset]"),
	}, nil
}

// Extract 使用 unsquashfs 将 imgFile 中从 offset 开始的 SquashFS 镜像
// 解压到 outDir。length 仅在旧版 unsquashfs 需要复制镜像时用于限定
// 数据长度，为 0 表示复制到文件末尾。
func (s *SquashfsCmd) Extract(imgFile, outDir string, offset, length int64) error {
	if offset < 0 {
		return fmt.Errorf("invalid squashfs offset: %d", offset)
	}
	if length < 0 {
		return fmt.Errorf("invalid squashfs length: %d", length)
	}

	if s.SupportOffset {
		return runUnsquashfs(imgFile, outDir, offset)
	}

	return s.extractWithoutOffset(imgFile, outDir, offset, length)
}

func runUnsquashfs(imgFile, outDir string, offset int64) error {
	out, err := exec.Command(
		"unsquashfs",
		"-no-progress",
		"-offset", strconv.FormatInt(offset, 10),
		"-d", outDir,
		imgFile,
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("unsquashfs failed: %w %s", err, out)
	}

	return nil
}

// extractWithoutOffset 兼容不支持 -offset 的旧版 unsquashfs：
// 将指定区间复制到临时文件后再解压。
func (s *SquashfsCmd) extractWithoutOffset(imgFile, outDir string, offset, length int64) error {
	tmpFile, err := os.CreateTemp("", "linglong-squashfs-*.img")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	rawFile, err := os.Open(imgFile)
	if err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("open image file: %w", err)
	}
	defer func() { _ = rawFile.Close() }()

	if _, err := rawFile.Seek(offset, io.SeekStart); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("seek offset: %w", err)
	}
	if length == 0 {
		_, err = io.Copy(tmpFile, rawFile)
	} else {
		_, err = io.CopyN(tmpFile, rawFile, length)
	}
	if err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("copy image data: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	return runUnsquashfs(tmpPath, outDir, 0)
}
