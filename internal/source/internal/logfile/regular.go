package logfile

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

func StatRegular(root *os.Root, name string) (fs.FileInfo, error) {
	return statRegular(root.Stat, name)
}

func StatRegularEntry(root *os.Root, name string) (fs.FileInfo, error) {
	return statRegular(root.Lstat, name)
}

func statRegular(stat func(string) (fs.FileInfo, error), name string) (fs.FileInfo, error) {
	info, err := stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	return info, nil
}

func OpenRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	return openRegular(root, name, root.Stat)
}

func OpenRegularEntry(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	return openRegular(root, name, root.Lstat)
}

func openRegular(root *os.Root, name string, stat func(string) (fs.FileInfo, error)) (*os.File, fs.FileInfo, error) {
	before, err := statRegular(stat, name)
	if err != nil {
		return nil, nil, err
	}
	// A swap to a pipe between Stat and Open must not block detail loading.
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		file.Close()
		return nil, nil, fmt.Errorf("%s changed while opening", name)
	}
	return file, opened, nil
}
