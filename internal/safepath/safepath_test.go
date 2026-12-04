package safepath

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateComponent(t *testing.T) {
	valid := []string{"org.deepin.demo", "binary", "develop", "a", "A-1_2.3"}
	for _, s := range valid {
		require.NoError(t, ValidateComponent(s), s)
	}

	invalid := []string{"", ".", "..", "../evil", "a/b", `a\b`, " org", "org/deepin"}
	for _, s := range invalid {
		require.Error(t, ValidateComponent(s), s)
	}
}

func TestValidateRel(t *testing.T) {
	for _, s := range []string{"a", "a/b", "./a/b"} {
		require.NoError(t, ValidateRel(filepath.Clean(s)), s)
	}

	for _, s := range []string{"", ".", "..", "../a", "/etc/passwd", "a/../../b"} {
		require.Error(t, ValidateRel(s), s)
	}
}

func TestMkdirAllFollowsInRootSymlink(t *testing.T) {
	assert := require.New(t)
	root := t.TempDir()

	// 合法结构：entries/share/x -> ../../files/share/x
	assert.NoError(os.MkdirAll(filepath.Join(root, "files/share/x"), 0o755))
	assert.NoError(os.MkdirAll(filepath.Join(root, "entries/share"), 0o755))
	assert.NoError(os.Symlink("../../files/share/x", filepath.Join(root, "entries/share/x")))

	d, err := Open(root)
	assert.NoError(err)
	defer d.Close()

	h, err := d.MkdirAll("entries/share/x/.elfsign", 0o755)
	assert.NoError(err)
	defer h.Close()

	// 最终落在链接目标上，而不是链接所在目录
	_, err = os.Stat(filepath.Join(root, "files/share/x/.elfsign"))
	assert.NoError(err)
}

func TestMkdirAllRejectsEscapingSymlink(t *testing.T) {
	cases := []struct {
		name   string
		target func(outside string) string
	}{
		{"absolute", func(outside string) string { return outside }},
		{"relative", func(string) string { return "../../../../../../tmp" }},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert := require.New(t)
			root := t.TempDir()
			outside := t.TempDir()

			assert.NoError(os.MkdirAll(filepath.Join(root, "entries/share"), 0o755))
			assert.NoError(os.Symlink(c.target(outside), filepath.Join(root, "entries/share/x")))

			d, err := Open(root)
			assert.NoError(err)
			defer d.Close()

			h, err := d.MkdirAll("entries/share/x/.elfsign", 0o755)
			if err == nil {
				_ = h.Close()
			}
			assert.Error(err)

			entries, err := os.ReadDir(outside)
			assert.NoError(err)
			assert.Empty(entries, "outside dir must not be written")
		})
	}
}

func TestMkdirAllRejectsDanglingSymlink(t *testing.T) {
	assert := require.New(t)
	root := t.TempDir()

	assert.NoError(os.MkdirAll(filepath.Join(root, "entries/share"), 0o755))
	assert.NoError(os.Symlink("/nonexistent/evil", filepath.Join(root, "entries/share/x")))

	d, err := Open(root)
	assert.NoError(err)
	defer d.Close()

	_, err = d.MkdirAll("entries/share/x/.elfsign", 0o755)
	assert.Error(err)
}

func TestCreate(t *testing.T) {
	assert := require.New(t)
	root := t.TempDir()

	d, err := Open(root)
	assert.NoError(err)
	defer d.Close()

	f, err := Create(d.File(), "a", 0o644)
	assert.NoError(err)
	assert.NoError(f.Close())

	// O_EXCL：不覆盖已有文件
	_, err = Create(d.File(), "a", 0o644)
	assert.Error(err)

	// 只接受单个组件
	for _, name := range []string{"", ".", "..", "a/b", `a\b`} {
		_, err := Create(d.File(), name, 0o644)
		assert.Error(err, name)
	}
}

func TestCreateDoesNotFollowSymlink(t *testing.T) {
	assert := require.New(t)
	root := t.TempDir()
	outside := t.TempDir()

	d, err := Open(root)
	assert.NoError(err)
	defer d.Close()

	assert.NoError(os.Symlink(filepath.Join(outside, "target"), filepath.Join(root, "link")))

	_, err = Create(d.File(), "link", 0o644)
	assert.Error(err)

	entries, err := os.ReadDir(outside)
	assert.NoError(err)
	assert.Empty(entries)
}
