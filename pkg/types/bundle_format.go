package types

const (
	// BundleFormatErofs 是 UAB bundle 的默认文件系统格式，
	// 兼容未在 meta.sections 中声明 bundleFormat 的旧产物。
	BundleFormatErofs = "erofs"
	// BundleFormatSquashfs 是 UAB bundle 的 SquashFS 文件系统格式。
	BundleFormatSquashfs = "squashfs"
)
