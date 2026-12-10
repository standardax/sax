//go:build !unix

package lock

import "errors"

func tryLockFile(path string) (func(), bool, error) {
	return nil, false, errors.New("Case.Exclusive needs a Unix host (file locks)")
}

func ownedDir(string) error { return nil }

func holderPID(string) int { return 0 }
