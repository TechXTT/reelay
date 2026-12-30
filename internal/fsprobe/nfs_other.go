//go:build !linux

package fsprobe

import "errors"

func checkNFSMount(string) error {
	return errors.New("NFS storage checks require Linux")
}

func CheckLocalDatabase(string) error {
	return errors.New("strict local database checks require Linux")
}
