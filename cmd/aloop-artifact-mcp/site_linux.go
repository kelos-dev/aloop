package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"
)

const (
	maxFiles     = 128
	maxSiteBytes = 4 << 20
)

var (
	sitePath      = regexp.MustCompile(`^([a-zA-Z0-9_-][a-zA-Z0-9_.-]*/)*[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.(html|css|js|svg|png|jpe?g|gif|webp|ico|woff2?)$`)
	sensitiveName = regexp.MustCompile(`(?i)(^|[/._-])(env|secrets?|credentials?|passwords?|tokens?|private[-_]?key|id_rsa|id_ed25519)([/._-]|$)`)
	errFile       = errors.New("expected a readable, regular site file without links")
	errSize       = errors.New("site exceeds 4 MiB including multipart headers")
)

func openSiteRoot(root string) (int, error) {
	if !filepath.IsAbs(root) || root == "/" || filepath.Clean(root) != root {
		return -1, errors.New("ALOOP_SITE_ROOT must be an absolute, clean path to a dedicated site directory")
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, root, &unix.OpenHow{
		Flags:   unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_PATH,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return -1, errors.New("cannot open ALOOP_SITE_ROOT without following symlinks")
	}
	return fd, nil
}

func (p *publisher) publishSite(ctx context.Context, _ *mcp.CallToolRequest, in siteInput) (*mcp.CallToolResult, artifact, error) {
	if len(in.Files) > maxFiles || !slices.Contains(in.Files, "index.html") {
		return nil, artifact{}, errors.New("list up to 128 files including index.html")
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	seen := make(map[string]bool)
	for _, name := range in.Files {
		if seen[name] || len(name) > 256 || !sitePath.MatchString(name) || sensitiveName.MatchString(name) {
			return nil, artifact{}, errors.New("expected unique, safe relative paths to static site assets")
		}
		seen[name] = true
		part, err := writer.CreateFormFile(name, filepath.Base(name))
		if err != nil {
			return nil, artifact{}, err
		}
		if err := p.copyFile(part, name, maxSiteBytes-body.Len()); err != nil {
			return nil, artifact{}, err
		}
	}
	if err := writer.Close(); err != nil || body.Len() > maxSiteBytes {
		return nil, artifact{}, errSize
	}
	if bytes.Contains(body.Bytes(), []byte(p.token)) {
		return nil, artifact{}, errors.New("site contains publisher credentials")
	}
	result, err := p.post(ctx, "", writer.FormDataContentType(), &body)
	return nil, result, err
}

func (p *publisher) copyFile(dst io.Writer, name string, remaining int) error {
	// Resolve the entire path against the pinned directory in one operation.
	fd, err := unix.Openat2(p.root, name, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return errFile
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return errFile
	}
	n, err := io.Copy(dst, io.LimitReader(file, int64(remaining)+1))
	if err != nil {
		return errFile
	}
	if n > int64(remaining) {
		return errSize
	}
	return nil
}
