package logfile

import (
	"errors"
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

var ErrIdentityChanged = errors.New("changed while opening")

func OpenRegularPath(name string) (*os.File, fs.FileInfo, error) {
	return openRegular(os.OpenFile, name, os.Stat)
}

func OpenRegularPathEntry(name string) (*os.File, fs.FileInfo, error) {
	return openRegular(os.OpenFile, name, os.Lstat)
}

func OpenRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	return openRegular(root.OpenFile, name, root.Stat)
}

func OpenRegularEntry(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	return openRegular(root.OpenFile, name, root.Lstat)
}

func openRegular(open func(string, int, fs.FileMode) (*os.File, error), name string, stat func(string) (fs.FileInfo, error)) (*os.File, fs.FileInfo, error) {
	before, err := statRegular(stat, name)
	if err != nil {
		return nil, nil, err
	}
	// A swap to a pipe between Stat and Open must not block detail loading.
	file, err := open(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if err := validateOpened(name, before, opened); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, opened, nil
}

func validateOpened(name string, before, opened fs.FileInfo) error {
	if !opened.Mode().IsRegular() {
		return fmt.Errorf("%s changed while opening", name)
	}
	if !os.SameFile(before, opened) {
		return fmt.Errorf("%s %w", name, ErrIdentityChanged)
	}
	return nil
}
