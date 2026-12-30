package cmd

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/myml/linglong-tools/v2/pkg/layer"
	"github.com/myml/linglong-tools/v2/pkg/uab"
	"github.com/spf13/cobra"
)

type ExtractArgs struct {
	File       string
	OutputFile string
	OutputDir  string
}

// initExtractCmd用于提取layer/uab文件的文件系统镜像
func initExtractCmd() *cobra.Command {
	var extractArgs = ExtractArgs{}
	extractCmd := cobra.Command{
		Use:   "extract",
		Short: "Extract filesystem image or contents from linglong layer/uab file",
		Example: `  # Extract filesystem contents to an empty directory
  linglong-tools extract -f ./test.uab -d /path/to/dir
  linglong-tools extract -f ./test.layer -d /path/to/dir
  # output bundle image (EROFS or SquashFS)
  linglong-tools extract -f ./test.uab -o app.img
  linglong-tools extract -f ./test.layer -o app.img
  # Mount an EROFS image to /tmp/test
  erofsfuse app.img /tmp/test`,
		Run: func(cmd *cobra.Command, args []string) {
			err := extractRun(extractArgs)
			if err != nil {
				log.Fatalln(err)
			}
		},
	}

	extractCmd.Flags().StringVarP(&extractArgs.File, "file", "f", "", "layer file")
	extractCmd.Flags().StringVarP(&extractArgs.OutputFile, "output", "o", "", "output file")
	extractCmd.Flags().StringVarP(&extractArgs.OutputDir, "dir", "d", "", "output directory")
	err := extractCmd.MarkFlagRequired("file")
	if err != nil {
		panic(err)
	}

	return &extractCmd
}

func extractRun(args ExtractArgs) error {
	switch ext := filepath.Ext(args.File); ext {
	case ".layer":
		layerFile, err := layer.NewLayer(args.File)
		if err != nil {
			return fmt.Errorf("create layer from file failed: %w", err)
		}
		defer layerFile.Close()
		return extract(args, layerFile)
	case ".uab":
		uabFile, err := uab.Open(args.File)
		if err != nil {
			return fmt.Errorf("open uab file: %w", err)
		}
		defer uabFile.Close()
		return extract(args, uabFile)
	default:
		return fmt.Errorf("file type %s is unsupported", args.File)
	}
}

type Extracter interface {
	Extract(outputDir string) error
	SaveBundle(outputFile string) error
}

func extract(args ExtractArgs, extracter Extracter) error {
	// 保存 bundle 镜像文件
	if len(args.OutputFile) > 0 {
		err := extracter.SaveBundle(args.OutputFile)
		if err != nil {
			return fmt.Errorf("save bundle file: %w", err)
		}
		return nil
	}
	// 检查
	if args.OutputDir == "" {
		return errors.New("please specific an output directory")
	}
	// 将文件系统镜像解压到目录
	entry, err := os.ReadDir(args.OutputDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check output dir: %w", err)
		}
	} else {
		if len(entry) > 0 {
			return fmt.Errorf("output should be an empty directory")
		}
	}
	err = extracter.Extract(args.OutputDir)
	if err != nil {
		return fmt.Errorf("extract file to directory failed: %w", err)
	}
	return nil
}
