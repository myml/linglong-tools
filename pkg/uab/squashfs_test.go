package uab

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/myml/linglong-tools/v2/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestBundleFormat(t *testing.T) {
	cases := []struct {
		name      string
		sections  map[string]string
		want      string
		wantError string
	}{
		{name: "omitted defaults to erofs", sections: map[string]string{}, want: types.BundleFormatErofs},
		{name: "erofs", sections: map[string]string{bundleFormatKey: types.BundleFormatErofs}, want: types.BundleFormatErofs},
		{name: "squashfs", sections: map[string]string{bundleFormatKey: types.BundleFormatSquashfs}, want: types.BundleFormatSquashfs},
		{name: "empty value", sections: map[string]string{bundleFormatKey: ""}, wantError: "unsupported bundle format"},
		{name: "unknown", sections: map[string]string{bundleFormatKey: "ext4"}, wantError: "unsupported bundle format"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := &UAB{metadata: types.UABFileMetaInfo{Sections: c.sections}}
			got, err := u.BundleFormat()
			if c.wantError != "" {
				require.ErrorContains(t, err, c.wantError)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func testMetaJSONWithBundleFormat(format string) string {
	return strings.Replace(
		testMetaJson,
		`"bundle": "linglong.bundle"`,
		fmt.Sprintf(`"bundle": "linglong.bundle",`+"\n"+`        "bundleFormat": %q`, format),
		1,
	)
}

func testAppLayerInfo(t *testing.T) []byte {
	t.Helper()

	var meta struct {
		Layers []struct {
			Info json.RawMessage `json:"info"`
		} `json:"layers"`
	}
	require.NoError(t, json.Unmarshal([]byte(testMetaJson), &meta))
	require.Len(t, meta.Layers, 2)

	return meta.Layers[1].Info
}

func TestExtractSquashfsUAB(t *testing.T) {
	for _, tool := range []string{"mksquashfs", "unsquashfs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}

	dir := t.TempDir()
	bundleRoot := filepath.Join(dir, "bundle-root")
	layerDir := filepath.Join(bundleRoot, "layers", "org.deepin.demo", "binary")
	require.NoError(t, os.MkdirAll(layerDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(layerDir, "info.json"), testAppLayerInfo(t), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(layerDir, "hello.txt"), []byte("hello squashfs"), 0o644))

	bundlePath := filepath.Join(dir, "bundle.squashfs")
	out, err := exec.Command("mksquashfs", bundleRoot, bundlePath, "-noappend", "-no-progress").CombinedOutput()
	require.NoErrorf(t, err, "mksquashfs failed: %s", out)

	uabPath, err := generateUABWithMeta(dir, bundlePath, testMetaJSONWithBundleFormat(types.BundleFormatSquashfs))
	require.NoError(t, err)

	u, err := Open(uabPath)
	require.NoError(t, err)
	defer func() { _ = u.Close() }()

	signDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(signDir, "hello.sig"), []byte("sign"), 0o644))
	require.NoError(t, u.InsertSign(signDir, false))

	outDir := filepath.Join(t.TempDir(), "out")
	require.NoError(t, u.Extract(outDir))

	hello, err := os.ReadFile(filepath.Join(outDir, "layers", "org.deepin.demo", "binary", "hello.txt"))
	require.NoError(t, err)
	require.Equal(t, []byte("hello squashfs"), hello)
	require.FileExists(t, filepath.Join(outDir, "layers", "org.deepin.demo", "binary", signRelPath, "hello.sig"))

	exported := filepath.Join(dir, "exported.squashfs")
	require.NoError(t, u.SaveBundle(exported))
	wantDigest, err := sha256File(bundlePath)
	require.NoError(t, err)
	gotDigest, err := sha256File(exported)
	require.NoError(t, err)
	require.Equal(t, wantDigest, gotDigest)

	// SaveErofs 保留为兼容别名。
	legacy := filepath.Join(dir, "exported-legacy.squashfs")
	require.NoError(t, u.SaveErofs(legacy))
	gotDigest, err = sha256File(legacy)
	require.NoError(t, err)
	require.Equal(t, wantDigest, gotDigest)
}

func TestExtractSquashfsRequiresUnsquashfs(t *testing.T) {
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "bundle.squashfs")
	require.NoError(t, os.WriteFile(bundlePath, []byte("not a real squashfs"), 0o644))

	uabPath, err := generateUABWithMeta(dir, bundlePath, testMetaJSONWithBundleFormat(types.BundleFormatSquashfs))
	require.NoError(t, err)

	u, err := Open(uabPath)
	require.NoError(t, err)
	defer func() { _ = u.Close() }()

	t.Setenv("PATH", t.TempDir())
	err = u.Extract(t.TempDir())
	require.ErrorContains(t, err, "unsquashfs not found")
}

func TestExtractRejectsUnknownBundleFormat(t *testing.T) {
	dir := t.TempDir()
	bundlePath := filepath.Join(dir, "bundle.erofs")
	require.NoError(t, os.WriteFile(bundlePath, []byte("bundle"), 0o644))

	uabPath, err := generateUABWithMeta(dir, bundlePath, testMetaJSONWithBundleFormat("ext4"))
	require.NoError(t, err)

	u, err := Open(uabPath)
	require.NoError(t, err)
	defer func() { _ = u.Close() }()

	err = u.Extract(t.TempDir())
	require.ErrorContains(t, err, "unsupported bundle format")
}
