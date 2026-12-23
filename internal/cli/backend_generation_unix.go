//go:build unix

package cli

import (
	"fmt"
	"os"
	"syscall"
)

func stateDBIdentity(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%T:%d:%d", st, st.Dev, st.Ino), true
}
