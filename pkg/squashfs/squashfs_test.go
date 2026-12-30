package squashfs

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSquashfsExtractWithOffset(t *testing.T) {
	for _, tool := range []string{"mksquashfs", "unsquashfs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}

	workdir := t.TempDir()
	src := filepath.Join(workdir, "src")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "sub", "file.txt"), []byte("hello offset"), 0o644))

	imgFile := filepath.Join(workdir, "test.squashfs")
	out, err := exec.Command("mksquashfs", src, imgFile, "-noappend", "-no-progress").CombinedOutput()
	require.NoErrorf(t, err, "mksquashfs failed: %s", out)

	img, err := os.ReadFile(imgFile)
	require.NoError(t, err)
	offset := 1024
	offsetFile := filepath.Join(workdir, "offset.bin")
	require.NoError(t, os.WriteFile(offsetFile, append(bytes.Repeat([]byte{0}, offset), img...), 0o644))
	info, err := os.Stat(offsetFile)
	require.NoError(t, err)

	cmd, err := NewSquashfsCmd()
	require.NoError(t, err)

	// 当前版本支持 -offset 时直接使用偏移解压；
	// 不支持时走临时文件回退路径。两条路径都需要验证。
	cmd.SupportOffset = true
	outDir := filepath.Join(workdir, "extract-offset")
	require.NoError(t, cmd.Extract(offsetFile, outDir, int64(offset), info.Size()-int64(offset)))
	content, err := os.ReadFile(filepath.Join(outDir, "sub", "file.txt"))
	require.NoError(t, err)
	require.Equal(t, []byte("hello offset"), content)

	cmd.SupportOffset = false
	outDir = filepath.Join(workdir, "extract-fallback")
	require.NoError(t, cmd.Extract(offsetFile, outDir, int64(offset), 0))
	content, err = os.ReadFile(filepath.Join(outDir, "sub", "file.txt"))
	require.NoError(t, err)
	require.Equal(t, []byte("hello offset"), content)
}

func TestNewSquashfsCmdMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := NewSquashfsCmd()
	require.ErrorContains(t, err, "unsquashfs not found")
}
