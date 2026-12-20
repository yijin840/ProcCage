package update

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

// Install stages files on the destination volume and swaps the executable
// last. Windows permits renaming a running image but won't unlink it until
// the process exits, so keep one previous executable beside it.
func (p *Package) Install(root string, restart func() error) (err error) {
	for _, dir := range []string{"bin", "licenses"} {
		info, e := os.Lstat(filepath.Join(root, dir))
		if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return invalid
		}
	}
	stage, err := os.MkdirTemp(root, ".update-")
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(stage)
		}
	}()
	type change struct {
		dst, src, old string
		had, placed   bool
	}
	var changes []*change
	for _, name := range files {
		dst := filepath.Join(root, name)
		c := &change{dst: dst, src: filepath.Join(stage, filepath.Base(dst)), old: filepath.Join(stage, filepath.Base(dst)+".old")}
		if name == "ProcCage.exe" {
			c.old = dst + ".previous"
		}
		info, e := os.Lstat(dst)
		if e == nil {
			if !info.Mode().IsRegular() {
				return invalid
			}
			c.had = true
			if info.Size() == int64(len(p.content[name])) {
				b, e := os.ReadFile(dst)
				if e != nil {
					return e
				}
				if bytes.Equal(b, p.content[name]) {
					continue
				}
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		if err = os.WriteFile(c.src, p.content[name], 0700); err != nil {
			return err
		}
		changes = append(changes, c)
	}
	var applied []*change
	defer func() {
		if err == nil {
			return
		}
		for i := len(applied) - 1; i >= 0; i-- {
			c := applied[i]
			if c.placed {
				if e := os.Remove(c.dst); e != nil {
					keep = true
				}
			}
			if c.had {
				if e := os.Rename(c.old, c.dst); e != nil {
					keep = true
				}
			}
		}
		if keep {
			err = errors.New("回滚未完成，已保留更新备份")
		}
	}()
	for _, c := range changes {
		if c.had {
			if err = os.Rename(c.dst, c.old); err != nil {
				return err
			}
		}
		applied = append(applied, c)
		if err = os.Rename(c.src, c.dst); err != nil {
			return err
		}
		c.placed = true
	}
	if restart != nil {
		return restart()
	}
	return nil
}
