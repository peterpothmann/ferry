package syncer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"

	"ferry/internal/fsys"
	"ferry/internal/shell"
)

type entry struct {
	rel  string // "/"-separated, relative to the root
	info Info
}

type ignorer []string

// ignorer returns the ignore patterns of p plus the temporary files of
// unfinished copies.
func (p Pair) ignorer() ignorer {
	return append(ignorer{PartPattern}, p.Ignore...)
}

// Fingerprint summarises names, sizes and modification times below the local
// root. It changes when any file there changes, without reading content.
func (p Pair) Fingerprint(ctx context.Context) (string, error) {
	es, err := walk(ctx, p.Left, p.LeftRoot, p.ignorer(), nil)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, e := range es {
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00", e.rel, e.info.Size, e.info.MTime)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (ig ignorer) match(name string) bool {
	for _, pat := range ig {
		if ok, _ := path.Match(pat, name); ok {
			return true
		}
	}
	return false
}

// walk lists regular files below root. Symlinks are skipped: on clusters
// they often point to large scratch areas that should not be synced.
func walk(ctx context.Context, f fsys.FS, root string, ig ignorer, report func(int)) ([]entry, error) {
	var out []entry
	var rec func(dir, prefix string) error
	rec = func(dir, prefix string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		es, err := f.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range es {
			if e.IsLink || ig.match(e.Name) {
				continue
			}
			rel := e.Name
			if prefix != "" {
				rel = prefix + "/" + e.Name
			}
			if e.IsDir {
				if err := rec(f.Join(dir, e.Name), rel); err != nil {
					return err
				}
				continue
			}
			if !e.Mode.IsRegular() {
				continue
			}
			out = append(out, entry{rel: rel, info: Info{Size: e.Size, MTime: e.ModTime.Unix()}})
			if report != nil && len(out)%500 == 0 {
				report(len(out))
			}
		}
		return nil
	}
	return out, rec(root, "")
}

// marker separates our output from anything a login profile prints.
const marker = "FERRY-OUTPUT-BEGIN"

// findCommand lists regular files with one `find` call on the server instead
// of one SFTP round trip per directory.
func findCommand(ig ignorer) string {
	var b strings.Builder
	b.WriteString("printf '" + marker + "\\0'; find . ")
	if len(ig) > 0 {
		b.WriteString(`\( `)
		for i, p := range ig {
			if i > 0 {
				b.WriteString(" -o ")
			}
			b.WriteString("-name " + shell.Quote(p))
		}
		b.WriteString(` \) -prune -o `)
	}
	b.WriteString(`-type f -printf '%P\0%s\0%T@\0'`)
	return b.String()
}

func parseFind(out []byte, ig ignorer) ([]entry, bool) {
	i := bytes.Index(out, []byte(marker+"\x00"))
	if i < 0 {
		return nil, false
	}
	fields := strings.Split(string(out[i+len(marker)+1:]), "\x00")
	var res []entry
	for j := 0; j+2 < len(fields); j += 3 {
		rel, sizeS, mtS := fields[j], fields[j+1], fields[j+2]
		size, err1 := strconv.ParseInt(sizeS, 10, 64)
		mt, err2 := strconv.ParseFloat(mtS, 64)
		if err1 != nil || err2 != nil || rel == "" {
			return nil, false
		}
		skip := false
		for _, part := range strings.Split(rel, "/") {
			if ig.match(part) {
				skip = true
				break
			}
		}
		if !skip {
			res = append(res, entry{rel: rel, info: Info{Size: size, MTime: int64(mt)}})
		}
	}
	return res, true
}

// scanRight uses `find` on the server when a runner is available and falls
// back to walking over SFTP.
func (p Pair) scanRight(ctx context.Context, ig ignorer, report func(int)) ([]entry, error) {
	if p.RightRunner != nil {
		var buf bytes.Buffer
		if _, err := p.RightRunner.Run(ctx, p.RightRoot, findCommand(ig), &buf); err == nil {
			if es, ok := parseFind(buf.Bytes(), ig); ok {
				return es, nil
			}
		} else if ctx.Err() != nil {
			return nil, err
		}
	}
	return walk(ctx, p.Right, p.RightRoot, ig, report)
}

func hashFile(ctx context.Context, f fsys.FS, p string) (string, error) {
	r, err := f.Open(p)
	if err != nil {
		return "", err
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashRight computes sha256 sums on the server with sha256sum, so the files
// do not have to be downloaded. Files it cannot handle are hashed over SFTP.
func (p Pair) hashRight(ctx context.Context, rels []string) (map[string]string, error) {
	out := map[string]string{}
	if p.RightRunner != nil {
		const maxArgs = 100
		for start := 0; start < len(rels); start += maxArgs {
			end := min(start+maxArgs, len(rels))
			var cmd strings.Builder
			cmd.WriteString("printf '" + marker + "\\n'; sha256sum --")
			for _, r := range rels[start:end] {
				cmd.WriteString(" " + shell.Quote(r))
			}
			var buf bytes.Buffer
			if _, err := p.RightRunner.Run(ctx, p.RightRoot, cmd.String(), &buf); err != nil && ctx.Err() != nil {
				return nil, err
			}
			for rel, sum := range parseSHA256(buf.String()) {
				out[rel] = sum
			}
		}
	}
	for _, rel := range rels {
		if _, ok := out[rel]; ok {
			continue
		}
		sum, err := hashFile(ctx, p.Right, p.rightPath(rel))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		out[rel] = sum
	}
	return out, nil
}

func parseSHA256(s string) map[string]string {
	out := map[string]string{}
	i := strings.Index(s, marker+"\n")
	if i < 0 {
		return out
	}
	for _, line := range strings.Split(s[i+len(marker)+1:], "\n") {
		// "<64 hex>  <name>". A leading backslash marks an escaped name,
		// those are left to the SFTP fallback.
		if len(line) < 67 || line[0] == '\\' || line[64:66] != "  " {
			continue
		}
		out[line[66:]] = line[:64]
	}
	return out
}
