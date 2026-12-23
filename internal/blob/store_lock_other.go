//go:build !unix && !windows

package blob

func lockStoreDir(string) (func(), error) {
	return func() {}, nil
}
