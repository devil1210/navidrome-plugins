//go:build !linux

package main

func initPlatform(_ string) (func(), error) {
	return func() {}, nil
}
