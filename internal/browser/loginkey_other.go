//go:build !darwin

package browser

// LoginKey keeps the key of the remembered logins in a file beside them.
func LoginKey(dir string) func(bool) ([]byte, error) { return fileKey(dir) }
