//go:build windows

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
	st, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%T:%d:%d", st, st.CreationTime.HighDateTime, st.CreationTime.LowDateTime), true
}
