package uab

import (
	"debug/elf"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/myml/linglong-tools/v2/internal/safepath"
	"github.com/myml/linglong-tools/v2/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestAppLayerPathRejectsInvalidComponents(t *testing.T) {
	cases := []struct {
		name       string
		id         string
		module     string
		wantPath   string
		wantErr    bool
		errContain []string
	}{
		{
			name:     "valid",
			id:       "org.deepin.demo",
			module:   "binary",
			wantPath: filepath.Join("layers", "org.deepin.demo", "binary"),
		},
		{
			name:       "id with traversal",
			id:         "../../tmp/evil",
			module:     "binary",
			wantErr:    true,
			errContain: []string{"id", "../../tmp/evil"},
		},
		{
			name:       "module is parent dir",
			id:         "org.deepin.demo",
			module:     "..",
			wantErr:    true,
			errContain: []string{"module", `".."`},
		},
		{
			name:       "id with backslash",
			id:         `..\evil`,
			module:     "binary",
			wantErr:    true,
			errContain: []string{"id", "evil"},
		},
		{
			name:       "empty id",
			id:         "",
			module:     "binary",
			wantErr:    true,
			errContain: []string{"id", `""`},
		},
		{
			name:       "empty module",
			id:         "org.deepin.demo",
			module:     "",
			wantErr:    true,
			errContain: []string{"module", `""`},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := &UAB{metadata: types.UABFileMetaInfo{
				Layers: []types.UABLayerInfo{{Info: types.LayerInfo{
					ID:     c.id,
					Kind:   "app",
					Module: c.module,
				}}},
			}}

			path, err := u.AppLayerPath()
			if c.wantErr {
				require.Error(t, err)
				require.Empty(t, path)
				for _, want := range c.errContain {
					require.Contains(t, err.Error(), want)
				}
				return
			}

			require.NoError(t, err)
			require.Equal(t, c.wantPath, path)
		})
	}
}

func TestAppInfoLayerPolicy(t *testing.T) {
	layer := func(id, kind string) types.UABLayerInfo {
		return types.UABLayerInfo{Info: types.LayerInfo{ID: id, Kind: kind, Module: "binary"}}
	}

	t.Run("two app layers", func(t *testing.T) {
		u := &UAB{metadata: types.UABFileMetaInfo{
			Layers: []types.UABLayerInfo{
				layer("org.deepin.app1", "app"),
				layer("org.deepin.app2", "app"),
			},
		}}

		_, err := u.AppInfo()
		require.ErrorContains(t, err, "2 app layers")
	})

	t.Run("app and runtime prefers app", func(t *testing.T) {
		app := layer("org.deepin.app", "app")
		u := &UAB{metadata: types.UABFileMetaInfo{
			Layers: []types.UABLayerInfo{layer("org.deepin.runtime", "runtime"), app},
		}}

		info, err := u.AppInfo()
		require.NoError(t, err)
		require.Equal(t, app.Info, info)
	})

	t.Run("sole runtime", func(t *testing.T) {
		rt := layer("org.deepin.runtime", "runtime")
		u := &UAB{metadata: types.UABFileMetaInfo{
			Layers: []types.UABLayerInfo{rt},
		}}

		info, err := u.AppInfo()
		require.NoError(t, err)
		require.Equal(t, rt.Info, info)
	})

	t.Run("no layers", func(t *testing.T) {
		u := &UAB{metadata: types.UABFileMetaInfo{}}

		_, err := u.AppInfo()
		require.Error(t, err)
	})
}

func TestReadMetaInfoRejectsMalformedSection(t *testing.T) {
	// generateMinimalUAB 需要 bundle 文件存在；meta 校验不关心 bundle 内容。
	newUAB := func(t *testing.T, mutate func(shdr []byte)) string {
		t.Helper()

		dir := t.TempDir()
		bundle := filepath.Join(dir, "bundle.ef")
		require.NoError(t, os.WriteFile(bundle, []byte("bundle"), 0o644))

		path, err := generateMinimalUAB(dir, bundle)
		require.NoError(t, err)

		patchMetaSectionHeader(t, path, mutate)
		return path
	}

	t.Run("declared size exceeds limit", func(t *testing.T) {
		path := newUAB(t, func(shdr []byte) {
			binary.LittleEndian.PutUint64(shdr[32:], maxMetaSize+1)
		})

		_, err := Open(path)
		require.Error(t, err)
		require.ErrorContains(t, err, "too large")
	})

	t.Run("section exceeds file size", func(t *testing.T) {
		path := newUAB(t, func(shdr []byte) {
			// 先写一个合法的 size，offset 由调用方在拿到文件大小后设置。
		})

		info, err := os.Stat(path)
		require.NoError(t, err)

		patchMetaSectionHeader(t, path, func(shdr []byte) {
			binary.LittleEndian.PutUint64(shdr[24:], uint64(info.Size()))
			binary.LittleEndian.PutUint64(shdr[32:], 16)
		})

		_, err = Open(path)
		require.Error(t, err)
		require.ErrorContains(t, err, "out of bounds")
	})

	t.Run("offset far beyond file size", func(t *testing.T) {
		path := newUAB(t, func(shdr []byte) {
			binary.LittleEndian.PutUint64(shdr[24:], math.MaxInt64)
			binary.LittleEndian.PutUint64(shdr[32:], 16)
		})

		_, err := Open(path)
		require.Error(t, err)
		require.ErrorContains(t, err, "out of bounds")
	})
}

// patchMetaSectionHeader 修改 ELF 中索引为 1 的 linglong.meta 段头。
func patchMetaSectionHeader(t *testing.T, path string, mutate func(shdr []byte)) {
	t.Helper()

	f, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	elfHeader := make([]byte, 64)
	_, err = f.ReadAt(elfHeader, 0)
	require.NoError(t, err)

	shoff := binary.LittleEndian.Uint64(elfHeader[40:])
	shentsize := binary.LittleEndian.Uint16(elfHeader[58:])
	shnum := binary.LittleEndian.Uint16(elfHeader[60:])
	require.Equal(t, uint16(3), shnum)
	require.Equal(t, uint16(64), shentsize)

	// 段头表第 0 项是 bundle，第 1 项是 meta。
	metaOffset := int64(shoff) + int64(shentsize)
	shdr := make([]byte, shentsize)
	_, err = f.ReadAt(shdr, metaOffset)
	require.NoError(t, err)

	mutate(shdr)

	_, err = f.WriteAt(shdr, metaOffset)
	require.NoError(t, err)
}

// TestExtractSignDirContainment 验证应用层目录中预置的逃逸符号链接不会把
// 签名文件写到输出目录之外。
func TestExtractSignDirContainment(t *testing.T) {
	cases := []struct {
		name   string
		target func(layerDir, outside string) string
	}{
		{"absolute", func(_, outside string) string { return outside }},
		{"relative", func(layerDir, outside string) string {
			rel, err := filepath.Rel(layerDir, outside)
			require.NoError(t, err)
			return rel
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			outputDir := t.TempDir()
			outside := t.TempDir()
			layerDir := filepath.Join(outputDir, "layers", "org.deepin.demo", "binary")
			require.NoError(t, os.MkdirAll(layerDir, 0o755))
			require.NoError(t, os.Symlink(c.target(layerDir, outside), filepath.Join(layerDir, "entries")))

			root, err := safepath.Open(layerDir)
			require.NoError(t, err)
			defer func() { _ = root.Close() }()

			signDir, err := root.MkdirAll(signRelPath, 0o755)
			if err == nil {
				_ = signDir.Close()
			}
			require.Error(t, err)

			entries, err := os.ReadDir(outside)
			require.NoError(t, err)
			require.Empty(t, entries, "outside dir must not be written")
		})
	}
}

// TestExtractRejectsEscapingSignDir 用伪造的 fsck.erofs 走完整 Extract 路径：
// 解压出的目录树含有指向外部的符号链接时，签名解压必须失败且外部目录保持为空。
func TestExtractRejectsEscapingSignDir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake fsck.erofs script requires linux")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not found")
	}

	cases := []struct {
		name  string
		setup string
	}{
		{
			name: "entries symlink",
			setup: `mkdir -p "$out/layers/org.deepin.demo/binary"
ln -s "$FAKE_EROFS_OUTSIDE" "$out/layers/org.deepin.demo/binary/entries"`,
		},
		{
			name:  "layers symlink",
			setup: `ln -s "$FAKE_EROFS_OUTSIDE" "$out/layers"`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert := require.New(t)

			uabDir := t.TempDir()
			bundle := filepath.Join(uabDir, "bundle.ef")
			assert.NoError(os.WriteFile(bundle, []byte("bundle"), 0o644))
			uabPath, err := generateMinimalUAB(uabDir, bundle)
			assert.NoError(err)

			signData := t.TempDir()
			assert.NoError(os.WriteFile(filepath.Join(signData, "hello.txt"), []byte("sign"), 0o644))

			u, err := Open(uabPath)
			assert.NoError(err)
			defer func() { _ = u.Close() }()
			assert.NoError(u.InsertSign(signData, false))

			outside := t.TempDir()
			binDir := t.TempDir()
			script := filepath.Join(binDir, "fsck.erofs")
			assert.NoError(os.WriteFile(script, []byte(`#!/bin/sh
if [ "$1" = "--help" ]; then
	echo "fsck.erofs --offset=N --extract=DIR IMAGE"
	exit 0
fi
out=
for arg in "$@"; do
	case "$arg" in
		--extract=*) out="${arg#--extract=}" ;;
	esac
done
if [ -z "$out" ]; then
	exit 1
fi
`+c.setup+`
`), 0o755))

			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("FAKE_EROFS_OUTSIDE", outside)

			err = u.Extract(t.TempDir())
			assert.Error(err)

			entries, err := os.ReadDir(outside)
			assert.NoError(err)
			assert.Empty(entries, "outside dir must not be written")
		})
	}
}

// 确保 metaSectionName 对应的段确实是索引 1，避免 patch 辅助函数与 ELF 布局脱节。
func TestMetaSectionIndex(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.ef")
	require.NoError(t, os.WriteFile(bundle, []byte("bundle"), 0o644))

	path, err := generateMinimalUAB(dir, bundle)
	require.NoError(t, err)

	f, err := elf.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	require.Greater(t, len(f.Sections), 1)
	require.Equal(t, metaSectionName, f.Sections[1].Name)
}
