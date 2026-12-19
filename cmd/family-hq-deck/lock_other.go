//go:build !linux

package main

import (
	"errors"
	"os"
)

func acquireReleaseLock(root string, exclusive bool) (*os.File, error) {
	return nil, errors.New("release activation and launcher locking require Linux")
}
