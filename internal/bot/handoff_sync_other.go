//go:build !unix

package bot

func syncDir(_ string) error {
	return nil
}
