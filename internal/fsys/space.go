package fsys

import "errors"

// Space returns the free and the total size in bytes of the file system that
// holds dir. Free is what the user may still write: locally Windows counts a
// disk quota, on the server it is what the file system reports to statvfs.
// Servers without the statvfs extension of OpenSSH return an error.
func Space(f FS, dir string) (free, total int64, err error) {
	switch f := f.(type) {
	case *Remote:
		c, err := f.client()
		if err != nil {
			return 0, 0, err
		}
		st, err := c.StatVFS(dir)
		if err != nil {
			return 0, 0, err
		}
		unit := st.Frsize
		if unit == 0 {
			unit = st.Bsize
		}
		return int64(st.Bavail * unit), int64(st.Blocks * unit), nil
	case Local:
		return localSpace(dir)
	}
	return 0, 0, errors.ErrUnsupported
}
