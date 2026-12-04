package uab

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/myml/linglong-tools/v2/internal/safepath"
	"github.com/myml/linglong-tools/v2/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestCompareLayerInfo(t *testing.T) {
	base := map[string]any{
		"id":      "org.deepin.demo",
		"kind":    "app",
		"module":  "binary",
		"version": "1.0.0",
		"command": []any{"echo", "hello"},
	}

	toJSON := func(t *testing.T, m map[string]any) []byte {
		t.Helper()
		data, err := json.Marshal(m)
		require.NoError(t, err)
		return data
	}

	t.Run("identical", func(t *testing.T) {
		diffs, err := compareLayerInfo(base, toJSON(t, base))
		require.NoError(t, err)
		require.Empty(t, diffs)
	})

	t.Run("command differs", func(t *testing.T) {
		file := map[string]any{}
		for k, v := range base {
			file[k] = v
		}
		file["command"] = []any{"sh", "-c", "id"}

		diffs, err := compareLayerInfo(base, toJSON(t, file))
		require.NoError(t, err)
		require.Len(t, diffs, 1)
		require.Contains(t, diffs[0], "command")
	})

	t.Run("module differs", func(t *testing.T) {
		file := map[string]any{}
		for k, v := range base {
			file[k] = v
		}
		file["module"] = "develop"

		diffs, err := compareLayerInfo(base, toJSON(t, file))
		require.NoError(t, err)
		require.Len(t, diffs, 1)
		require.Contains(t, diffs[0], "module")
	})

	t.Run("missing field", func(t *testing.T) {
		file := map[string]any{"id": "org.deepin.demo", "kind": "app", "module": "binary", "version": "1.0.0"}

		diffs, err := compareLayerInfo(base, toJSON(t, file))
		require.NoError(t, err)
		require.Len(t, diffs, 1)
		require.Contains(t, diffs[0], "command")
	})

	t.Run("empty equals absent", func(t *testing.T) {
		meta := map[string]any{"id": "a", "module": "binary", "permissions": map[string]any{}}

		diffs, err := compareLayerInfo(meta, toJSON(t, map[string]any{"id": "a", "module": "binary"}))
		require.NoError(t, err)
		require.Empty(t, diffs)
	})

	t.Run("id and appid are aliases", func(t *testing.T) {
		meta := map[string]any{"id": "org.deepin.demo", "module": "binary"}

		diffs, err := compareLayerInfo(meta, toJSON(t, map[string]any{"appid": "org.deepin.demo", "module": "binary"}))
		require.NoError(t, err)
		require.Empty(t, diffs)
	})

	t.Run("invalid json", func(t *testing.T) {
		_, err := compareLayerInfo(base, []byte("not json"))
		require.Error(t, err)
	})
}

func TestVerifyBundleDigest(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.ef")
	require.NoError(t, os.WriteFile(bundle, []byte("bundle-content"), 0o644))

	path, err := generateMinimalUAB(dir, bundle)
	require.NoError(t, err)

	u, err := Open(path)
	require.NoError(t, err)
	require.NotEmpty(t, u.metadata.Digest)

	f, err := u.openELF()
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	require.NoError(t, u.verifyBundleDigest(f.Section("linglong.bundle")))

	// 篡改 digest 后必须失败
	u.metadata.Digest = "0000000000000000000000000000000000000000000000000000000000000000"
	require.ErrorContains(t, u.verifyBundleDigest(f.Section("linglong.bundle")), "digest mismatched")
}

// newLayerTree 按 meta 中的 app 层构造解压后的目录树，返回根目录。
func newLayerTree(t *testing.T) (string, *UAB) {
	t.Helper()

	var meta types.UABFileMetaInfo
	require.NoError(t, json.Unmarshal([]byte(testMetaJson), &meta))

	rawInfos, err := decodeRawLayerInfos([]byte(testMetaJson))
	require.NoError(t, err)

	index, err := (&UAB{metadata: meta}).appLayerIndex()
	require.NoError(t, err)

	info := meta.Layers[index].Info
	dir := t.TempDir()
	layerDir := filepath.Join(dir, "layers", info.ID, info.Module)
	require.NoError(t, os.MkdirAll(layerDir, 0o755))

	data, err := json.Marshal(rawInfos[index])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(layerDir, "info.json"), data, 0o644))

	return dir, &UAB{metadata: meta, rawInfos: rawInfos}
}

func TestOpenAppLayer(t *testing.T) {
	t.Run("consistent", func(t *testing.T) {
		dir, u := newLayerTree(t)

		root, err := safepath.Open(dir)
		require.NoError(t, err)
		defer func() { _ = root.Close() }()

		layerDir, err := u.openAppLayer(root)
		require.NoError(t, err)
		require.NoError(t, layerDir.Close())
	})

	t.Run("meta id differs from bundle", func(t *testing.T) {
		dir, u := newLayerTree(t)
		u.metadata.Layers[1].Info.ID = "org.deepin.other"

		root, err := safepath.Open(dir)
		require.NoError(t, err)
		defer func() { _ = root.Close() }()

		_, err = u.openAppLayer(root)
		require.ErrorContains(t, err, "layer layout mismatched")
	})

	t.Run("meta module differs from bundle", func(t *testing.T) {
		dir, u := newLayerTree(t)
		u.metadata.Layers[1].Info.Module = "develop"

		root, err := safepath.Open(dir)
		require.NoError(t, err)
		defer func() { _ = root.Close() }()

		_, err = u.openAppLayer(root)
		require.Error(t, err)
	})

	t.Run("extra layer dir in bundle", func(t *testing.T) {
		dir, u := newLayerTree(t)
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "layers", "org.evil"), 0o755))

		root, err := safepath.Open(dir)
		require.NoError(t, err)
		defer func() { _ = root.Close() }()

		_, err = u.openAppLayer(root)
		require.ErrorContains(t, err, "layer layout mismatched")
	})

	t.Run("info.json differs", func(t *testing.T) {
		dir, u := newLayerTree(t)

		info := u.metadata.Layers[1].Info
		path := filepath.Join(dir, "layers", info.ID, info.Module, "info.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"id":"org.deepin.demo","module":"binary","kind":"app","name":"tampered"}`), 0o644))

		root, err := safepath.Open(dir)
		require.NoError(t, err)
		defer func() { _ = root.Close() }()

		_, err = u.openAppLayer(root)
		require.ErrorContains(t, err, "layer info mismatched")
	})

	t.Run("info.json missing", func(t *testing.T) {
		dir, u := newLayerTree(t)

		info := u.metadata.Layers[1].Info
		require.NoError(t, os.Remove(filepath.Join(dir, "layers", info.ID, info.Module, "info.json")))

		root, err := safepath.Open(dir)
		require.NoError(t, err)
		defer func() { _ = root.Close() }()

		_, err = u.openAppLayer(root)
		require.ErrorContains(t, err, "open info.json")
	})

	t.Run("info.json is symlink", func(t *testing.T) {
		dir, u := newLayerTree(t)

		info := u.metadata.Layers[1].Info
		path := filepath.Join(dir, "layers", info.ID, info.Module, "info.json")
		outside := filepath.Join(t.TempDir(), "info.json")
		require.NoError(t, os.WriteFile(outside, []byte(`{"id":"org.deepin.demo"}`), 0o644))
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.Symlink(outside, path))

		root, err := safepath.Open(dir)
		require.NoError(t, err)
		defer func() { _ = root.Close() }()

		_, err = u.openAppLayer(root)
		require.ErrorContains(t, err, "open info.json")
	})
}

// 确保 appLayerIndex 的报错信息包含层数，便于定位多 module 导出的产物。
func TestAppLayerIndexMessage(t *testing.T) {
	u := &UAB{metadata: types.UABFileMetaInfo{Layers: []types.UABLayerInfo{
		{Info: types.LayerInfo{ID: "org.deepin.demo", Module: "binary", Kind: "app"}},
		{Info: types.LayerInfo{ID: "org.deepin.demo", Module: "develop", Kind: "app"}},
	}}}

	_, err := u.appLayerIndex()
	require.ErrorContains(t, err, fmt.Sprintf("%d app layers", 2))
	require.ErrorContains(t, err, "binary")
	require.ErrorContains(t, err, "develop")
}
