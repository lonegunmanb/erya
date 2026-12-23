//go:build !unix && !windows

package cli

func stateDBIdentity(string) (string, bool) {
	return "", false
}
