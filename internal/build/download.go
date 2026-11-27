package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// ErrBadQcow2 is returned when a downloaded base image lacks the qcow2 magic.
var ErrBadQcow2 = errors.New("not a qcow2 image")

// BaseImageURL is the Ubuntu Minimal cloud image used for the golden image.
// The destination filename is chosen by the caller.
const BaseImageURL = "https://cloud-images.ubuntu.com/minimal/releases/noble/release/ubuntu-24.04-minimal-cloudimg-amd64.img"

var qcow2Magic = []byte{0x51, 0x46, 0x49, 0xfb} // "QFI\xfb"

// DownloadBase fetches url to dest, unless dest already exists. A downloaded
// file must start with the qcow2 magic; otherwise it is deleted and
// ErrBadQcow2 is returned. Successful downloads are made read-only (0444).
func DownloadBase(ctx context.Context, dest, url string, logf func(string)) error {
	if _, err := os.Stat(dest); err == nil {
		if logf != nil {
			logf("Base image already exists: " + dest)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if logf != nil {
		logf("Downloading base image from " + url)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(dest)
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}

	probe, err := os.Open(dest)
	if err != nil {
		os.Remove(dest)
		return err
	}
	magic := make([]byte, len(qcow2Magic))
	_, readErr := io.ReadFull(probe, magic)
	probe.Close()
	if readErr != nil || !bytes.Equal(magic, qcow2Magic) {
		os.Remove(dest)
		return ErrBadQcow2
	}
	if err := os.Chmod(dest, 0444); err != nil {
		return err
	}
	return nil
}
