package layer

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/myml/linglong-tools/v2/internal/safepath"
	"github.com/myml/linglong-tools/v2/pkg/types"
	"github.com/stretchr/testify/require"
)

// requireErofsTools 在缺少 erofs 工具时跳过需要真实镜像的用例。
func requireErofsTools(t *testing.T) {
	t.Helper()
	for _, name := range []string{"mkfs.erofs", "fsck.erofs"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not found, skip", name)
		}
	}
}

// buildErofsImage 用 mkfs.erofs 把目录打包成镜像。
func buildErofsImage(t *testing.T, src string) []byte {
	t.Helper()
	img := filepath.Join(t.TempDir(), "test.erofs")
	out, err := exec.Command("mkfs.erofs", img, src).CombinedOutput()
	require.NoError(t, err, string(out))
	data, err := os.ReadFile(img)
	require.NoError(t, err)
	return data
}

// buildSignedLayer 复用 testdata/test.layer 的头部，追加 erofs 镜像后插入签名。
func buildSignedLayer(t *testing.T, erofsData []byte, signDir string) string {
	t.Helper()
	head, err := os.ReadFile("testdata/test.layer")
	require.NoError(t, err)

	base := filepath.Join(t.TempDir(), "base.layer")
	require.NoError(t, os.WriteFile(base, head, 0o644))

	f, err := os.OpenFile(base, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.Write(erofsData)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	baseLayer, err := NewLayer(base)
	require.NoError(t, err)

	signed := filepath.Join(t.TempDir(), "signed.layer")
	require.NoError(t, baseLayer.InsertSign(signed, signDir))
	return signed
}

// buildLayerWithSign 构造一个带指定 erofs 与签名 tar 的 layer 文件。
func buildLayerWithSign(t *testing.T, erofsData, signData []byte) string {
	t.Helper()

	meta := types.LayerFileMetaInfo{}
	meta.Info.Appid = "org.deepin.test"
	meta.ErofsSize = uint64(len(erofsData))
	meta.SignSize = uint64(len(signData))
	payload, err := json.Marshal(meta)
	require.NoError(t, err)

	head := []byte("<<< deepin linglong layer archive >>>")
	require.LessOrEqual(t, len(head), 40)

	var buf bytes.Buffer
	buf.Write(head)
	buf.Write(bytes.Repeat([]byte{0}, 40-len(head)))
	require.NoError(t, binary.Write(&buf, binary.LittleEndian, uint32(len(payload))))
	buf.Write(payload)
	buf.Write(erofsData)
	buf.Write(signData)

	file := filepath.Join(t.TempDir(), "test.layer")
	require.NoError(t, os.WriteFile(file, buf.Bytes(), 0o644))
	return file
}

// buildSignTar 构造只含一个普通文件条目的签名 tar。
func buildSignTar(t *testing.T, name string, content []byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}))
	_, err := tw.Write(content)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	return buf.Bytes()
}

// entries 指向根目录外时，MkdirAll 必须报错且不写外部目录。
func TestSignDirRejectsEscapingSymlink(t *testing.T) {
	assert := require.New(t)

	base := t.TempDir()
	outputDir := filepath.Join(base, "output")
	external := filepath.Join(base, "external")
	assert.NoError(os.MkdirAll(outputDir, 0o755))
	assert.NoError(os.MkdirAll(external, 0o755))
	assert.NoError(os.Symlink(external, filepath.Join(outputDir, "entries")))

	root, err := safepath.Open(outputDir)
	assert.NoError(err)
	defer func() { _ = root.Close() }()

	signDir, err := root.MkdirAll(signRelPath, 0o755)
	assert.Error(err)
	if signDir != nil {
		_ = signDir.Close()
	}

	entries, err := os.ReadDir(external)
	assert.NoError(err)
	assert.Empty(entries)
}

// entries 指向根目录内部的 ../.. 路径时，应安全解析并在根内创建。
func TestSignDirAllowsRootInternalSymlink(t *testing.T) {
	assert := require.New(t)

	outputDir := t.TempDir()
	assert.NoError(os.MkdirAll(filepath.Join(outputDir, "files", "x"), 0o755))
	assert.NoError(os.Symlink("../../files/x", filepath.Join(outputDir, "entries")))

	root, err := safepath.Open(outputDir)
	assert.NoError(err)
	defer func() { _ = root.Close() }()

	signDir, err := root.MkdirAll(signRelPath, 0o755)
	assert.NoError(err)
	assert.NoError(signDir.Close())

	want := filepath.Join(outputDir, "files", "x", "share", "deepin-elf-verify", ".elfsign")
	info, err := os.Stat(want)
	assert.NoError(err)
	assert.True(info.IsDir())
}

// 签名 tar 中带 ../ 的条目必须被拒绝，且不产生输出目录之外的文件。
func TestExtractSignRejectsTraversal(t *testing.T) {
	assert := require.New(t)

	base := t.TempDir()
	outputDir := filepath.Join(base, "output")
	assert.NoError(os.MkdirAll(outputDir, 0o755))

	layerPath := buildLayerWithSign(t, []byte("fake erofs data"),
		buildSignTar(t, "../outside/pwned", []byte("pwned")))
	l, err := NewLayer(layerPath)
	assert.NoError(err)
	assert.True(l.HasSign())

	assert.Error(l.ExtractSign(outputDir))

	_, err = os.Stat(filepath.Join(base, "outside", "pwned"))
	assert.ErrorIs(err, os.ErrNotExist)
}

// ExtractSign 对合法签名 tar 仍应正常解压。
func TestExtractSignNormal(t *testing.T) {
	assert := require.New(t)

	layerPath := buildLayerWithSign(t, []byte("fake erofs data"),
		buildSignTar(t, "00/abcdef", []byte("deadbeef")))
	l, err := NewLayer(layerPath)
	assert.NoError(err)

	outputDir := t.TempDir()
	assert.NoError(l.ExtractSign(outputDir))

	data, err := os.ReadFile(filepath.Join(outputDir, "00", "abcdef"))
	assert.NoError(err)
	assert.Equal("deadbeef", string(data))
}

// 正向用例：erofs 中的 entries 链接指向根内 files/x，签名应落在解析后的目录。
func TestExtractWithRootInternalSymlink(t *testing.T) {
	requireErofsTools(t)
	assert := require.New(t)

	src := t.TempDir()
	assert.NoError(os.MkdirAll(filepath.Join(src, "files", "x"), 0o755))
	assert.NoError(os.Symlink("../../files/x", filepath.Join(src, "entries")))

	signDir := filepath.Join(t.TempDir(), "sign")
	assert.NoError(os.MkdirAll(filepath.Join(signDir, "00"), 0o755))
	assert.NoError(os.WriteFile(filepath.Join(signDir, "00", "abcdef"), []byte("deadbeef"), 0o644))

	layerPath := buildSignedLayer(t, buildErofsImage(t, src), signDir)
	l, err := NewLayer(layerPath)
	assert.NoError(err)
	assert.True(l.HasSign())

	outputDir := t.TempDir()
	assert.NoError(l.Extract(outputDir))

	want := filepath.Join(outputDir, "files", "x", "share", "deepin-elf-verify", ".elfsign", "00", "abcdef")
	data, err := os.ReadFile(want)
	assert.NoError(err)
	assert.Equal("deadbeef", string(data))
}

// 回归用例：erofs 预置指向根外的 entries 链接时，Extract 必须失败且不写外部目录。
func TestExtractRejectsEscapingSymlink(t *testing.T) {
	requireErofsTools(t)
	assert := require.New(t)

	external := t.TempDir()
	src := t.TempDir()
	assert.NoError(os.Symlink(external, filepath.Join(src, "entries")))

	signDir := filepath.Join(t.TempDir(), "sign")
	assert.NoError(os.MkdirAll(signDir, 0o755))
	assert.NoError(os.WriteFile(filepath.Join(signDir, "pwned"), []byte("pwned"), 0o644))

	layerPath := buildSignedLayer(t, buildErofsImage(t, src), signDir)
	l, err := NewLayer(layerPath)
	assert.NoError(err)
	assert.True(l.HasSign())

	outputDir := t.TempDir()
	assert.Error(l.Extract(outputDir))

	entries, err := os.ReadDir(external)
	assert.NoError(err)
	assert.Empty(entries)
}

// TestParseMetaInfoRejectsOversizedInfo 拒绝声明超大 JSON 长度的头部，
// 避免按攻击者声明的大小分配内存。
func TestParseMetaInfoRejectsOversizedInfo(t *testing.T) {
	assert := require.New(t)

	var buf bytes.Buffer
	head := []byte("<<< deepin linglong layer archive >>>")
	buf.Write(head)
	buf.Write(bytes.Repeat([]byte{0}, 40-len(head)))
	assert.NoError(binary.Write(&buf, binary.LittleEndian, uint32(maxMetaSize+1)))

	_, err := ParseMetaInfo(bytes.NewReader(buf.Bytes()))
	assert.ErrorContains(err, "too large")
}
