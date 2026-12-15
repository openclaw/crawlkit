package store

import "golang.org/x/sys/windows"

func publishDBFile(_ int, temp, path string) (consumed bool, err error) {
	from, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return false, err
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	err = windows.MoveFile(from, to)
	return err == nil, err
}
