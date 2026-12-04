package cmd

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/myml/linglong-tools/v2/pkg/layer"
	"github.com/myml/linglong-tools/v2/pkg/uab"
	"github.com/spf13/cobra"
)

type InsertArgs struct {
	Update     bool
	InputFile  string
	SignDir    string
	OutputFile string
}

func initInsertCmd() *cobra.Command {
	signArgs := InsertArgs{}
	signCmd := cobra.Command{
		Use:   "insert",
		Short: "Add sign files to linglong uab file",
		Example: `  # Insert sign files to uab file
  linglong-tools insert -f ./test.layer -d ./signs
  # Update sign data
  linglong-tools insert -f ./test.uab -d ./signs
  # Without changing the original file
  linglong-tools insert -f ./test.uab -d ./signs -o ./signed.uab
  `,
		Run: func(cmd *cobra.Command, args []string) {
			err := insertRun(signArgs)
			if err != nil {
				log.Fatalln(err)
			}
		},
	}
	signCmd.Flags().BoolVarP(&signArgs.Update, "update", "u", false, "update sign data")
	signCmd.Flags().StringVarP(&signArgs.InputFile, "file", "f", "", "uab file")
	signCmd.Flags().StringVarP(&signArgs.SignDir, "directory", "d", "", "sign directory")
	signCmd.Flags().StringVarP(&signArgs.OutputFile, "output", "o", "", "output file")
	err := signCmd.MarkFlagRequired("file")
	if err != nil {
		panic(err)
	}
	err = signCmd.MarkFlagRequired("directory")
	if err != nil {
		panic(err)
	}

	return &signCmd
}

func insertRun(args InsertArgs) error {
	switch ext := filepath.Ext(args.InputFile); ext {
	case ".layer":
		return insert2Layer(args)
	case ".uab":
		return insert2UAB(args)
	default:
		return fmt.Errorf("file type %s is unsupported", args.InputFile)
	}
}

func preSignDiectory(dir string) error {
	files, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read dir %s failed: %w", dir, err)
	}
	for i := range files {
		name := files[i].Name()
		// 以 "." 开头的名字（"."、".."、"..bashrc"）会把 tierDir 解析到
		// 父目录，进而把文件 rename 出用户指定目录，必须跳过。
		if len(name) <= 2 || name[0] == '.' {
			continue
		}
		tierDir, tierName := filepath.Join(dir, name[:2]), name[2:]
		_, err = os.Stat(tierDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				err := os.Mkdir(tierDir, 0o755)
				if err != nil {
					return fmt.Errorf("create tier dir %s failed: %w", tierDir, err)
				}
			} else {
				return fmt.Errorf("stat dir %s error: %w", tierDir, err)
			}
		}
		err = os.Rename(filepath.Join(dir, name), filepath.Join(tierDir, tierName))
		if err != nil {
			return fmt.Errorf("rename file %s to %s failed: %w", name, tierName, err)
		}
	}
	return nil
}

func CopyFile(src, dst string) error {
	// 打开源文件
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	// 创建目标文件
	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	// 复制文件内容
	_, err = io.Copy(dstFile, srcFile)
	return err
}

func insert2UAB(args InsertArgs) error {
	info, err := os.Stat(args.SignDir)
	if err != nil {
		return fmt.Errorf("stat directory %s: %w", args.SignDir, err)
	}

	if !info.IsDir() {
		return fmt.Errorf("%s isn't a directory", args.SignDir)
	}

	err = preSignDiectory(args.SignDir)
	if err != nil {
		return fmt.Errorf("preSignDiectory failed: %w", err)
	}

	targetFile := args.InputFile
	if len(args.OutputFile) > 0 {
		err = CopyFile(args.InputFile, args.OutputFile)
		if err != nil {
			return fmt.Errorf("copy file failed: %w", err)
		}

		targetFile = args.OutputFile
	}

	uab, err := uab.Open(targetFile)
	if err != nil {
		return fmt.Errorf("open uab file: %w", err)
	}
	defer uab.Close()

	// 如果不存在签名，则更新改为false，避免更新失败
	if args.Update && !uab.HasSign() {
		args.Update = false
	}
	return uab.InsertSign(args.SignDir, args.Update)
}

func insert2Layer(args InsertArgs) error {
	err := preSignDiectory(args.SignDir)
	if err != nil {
		return fmt.Errorf("preSignDiectory failed: %w", err)
	}
	layer, err := layer.NewLayer(args.InputFile)
	if err != nil {
		return fmt.Errorf("open layer file: %w", err)
	}
	outputFile := args.OutputFile
	if len(outputFile) == 0 {
		outputFile = args.InputFile
	}
	err = layer.InsertSign(outputFile, args.SignDir)
	if err != nil {
		return fmt.Errorf("insert sign: %w", err)
	}
	return nil
}
