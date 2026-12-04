package tarutils

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// buildTar 用给定的 header 与内容构造一个 tar 流。
func buildTar(t *testing.T, entries []tar.Header, contents [][]byte) *bytes.Reader {
	t.Helper()

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i := range entries {
		h := entries[i]
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		h.Size = int64(len(contents[i]))
		require.NoError(t, tw.WriteHeader(&h))
		if h.Size > 0 {
			_, err := tw.Write(contents[i])
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())

	return bytes.NewReader(buf.Bytes())
}

func TestExtractTarNormal(t *testing.T) {
	assert := require.New(t)
	dir := t.TempDir()

	r := buildTar(t,
		[]tar.Header{{Name: "./00/abcdef", Mode: 0o644}},
		[][]byte{[]byte("deadbeef")},
	)
	assert.NoError(ExtractTar(r, dir))

	data, err := os.ReadFile(filepath.Join(dir, "00/abcdef"))
	assert.NoError(err)
	assert.Equal("deadbeef", string(data))
}

func TestExtractTarRejectsTraversal(t *testing.T) {
	cases := []struct {
		name string
		path string
	}{
		{"parent", "../../pwned"},
		{"nested parent", "00/../../pwned"},
		{"absolute", "/tmp/pwned"},
		{"dotdot only", ".."},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert := require.New(t)
			outside := t.TempDir()
			dir := filepath.Join(outside, "out")
			assert.NoError(os.Mkdir(dir, 0o755))

			r := buildTar(t,
				[]tar.Header{{Name: c.path, Mode: 0o644}},
				[][]byte{[]byte("pwned")},
			)
			assert.Error(ExtractTar(r, dir))

			// 输出目录之外不应出现任何新文件
			entries, err := os.ReadDir(outside)
			assert.NoError(err)
			assert.Len(entries, 1)
			assert.Equal("out", entries[0].Name())
		})
	}
}

func TestExtractTarRejectsLinkEntries(t *testing.T) {
	cases := []struct {
		name     string
		typeflag byte
		linkname string
	}{
		{"symlink", tar.TypeSymlink, "/etc/passwd"},
		{"hardlink", tar.TypeLink, "../../etc/passwd"},
		{"fifo", tar.TypeFifo, ""},
		{"char device", tar.TypeChar, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert := require.New(t)
			dir := t.TempDir()

			r := buildTar(t,
				[]tar.Header{{Name: "evil", Typeflag: c.typeflag, Linkname: c.linkname, Mode: 0o644}},
				[][]byte{{}},
			)
			assert.Error(ExtractTar(r, dir))

			entries, err := os.ReadDir(dir)
			assert.NoError(err)
			assert.Empty(entries)
		})
	}
}

func TestExtractTarDoesNotOverwrite(t *testing.T) {
	assert := require.New(t)
	dir := t.TempDir()

	existing := filepath.Join(dir, "00", "abcdef")
	assert.NoError(os.MkdirAll(filepath.Dir(existing), 0o755))
	assert.NoError(os.WriteFile(existing, []byte("original"), 0o644))

	r := buildTar(t,
		[]tar.Header{{Name: "00/abcdef", Mode: 0o644}},
		[][]byte{[]byte("pwned")},
	)
	assert.Error(ExtractTar(r, dir))

	data, err := os.ReadFile(existing)
	assert.NoError(err)
	assert.Equal("original", string(data))
}

func TestExtractTarLimits(t *testing.T) {
	t.Run("entries", func(t *testing.T) {
		assert := require.New(t)
		dir := t.TempDir()

		var headers []tar.Header
		var contents [][]byte
		for i := 0; i < 5; i++ {
			headers = append(headers, tar.Header{Name: string(rune('a' + i)), Mode: 0o644})
			contents = append(contents, []byte("x"))
		}

		limits := DefaultLimits
		limits.MaxEntries = 3

		err := ExtractTarWithLimits(buildTar(t, headers, contents), dir, limits)
		assert.ErrorContains(err, "more than 3 entries")
	})

	t.Run("file size", func(t *testing.T) {
		assert := require.New(t)
		dir := t.TempDir()

		limits := DefaultLimits
		limits.MaxFileSize = 4

		r := buildTar(t,
			[]tar.Header{{Name: "big", Mode: 0o644}},
			[][]byte{[]byte("0123456789")},
		)
		err := ExtractTarWithLimits(r, dir, limits)
		assert.ErrorContains(err, "too large")
	})

	t.Run("total size", func(t *testing.T) {
		assert := require.New(t)
		dir := t.TempDir()

		limits := DefaultLimits
		limits.MaxFileSize = 100
		limits.MaxTotalSize = 10

		var headers []tar.Header
		var contents [][]byte
		for i := 0; i < 3; i++ {
			headers = append(headers, tar.Header{Name: string(rune('a' + i)), Mode: 0o644})
			contents = append(contents, []byte("0123456789"))
		}

		err := ExtractTarWithLimits(buildTar(t, headers, contents), dir, limits)
		assert.ErrorContains(err, "more than 10 bytes")
	})
}

// TestExtractTarNoFDLeak 回归循环内 defer 导致的 fd 泄漏。
func TestExtractTarNoFDLeak(t *testing.T) {
	assert := require.New(t)
	dir := t.TempDir()

	before := countFDs(t)

	var headers []tar.Header
	var contents [][]byte
	for i := 0; i < 3000; i++ {
		headers = append(headers, tar.Header{
			Name: filepath.Join("00", string(rune('a'+i%26))+string(rune('a'+i/26))),
			Mode: 0o644,
		})
		contents = append(contents, []byte("x"))
	}

	assert.NoError(ExtractTar(buildTar(t, headers, contents), dir))

	after := countFDs(t)
	assert.LessOrEqual(after-before, 5, "fd count grew from %d to %d", before, after)
}

func countFDs(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("read /proc/self/fd: %v", err)
	}

	return len(entries)
}
