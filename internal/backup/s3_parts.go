package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Large files and versioned buckets.

const (
	maxParts     = 9000 // S3 takes 10,000
	partTries    = 4
	oldUploadAge = 3 * 24 * time.Hour // longer than any run sends copies
)

// partSizeFor grows the parts of a file that would need too many.
func partSizeFor(size, part int64) int64 {
	const mib = 1 << 20
	if need := (size + maxParts - 1) / maxParts; need > part {
		return (need + mib - 1) / mib * mib
	}
	return part
}

func (c *s3Client) putParts(ctx context.Context, name string, f io.ReaderAt, size int64) (err error) {
	key := c.key(name)
	a, err := c.do(ctx, "POST", key, url.Values{"uploads": {""}}, nil, 0)
	if err != nil {
		return err
	}
	var up struct {
		ID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(a.body, &up); err != nil || up.ID == "" {
		return errors.New("the storage gave no id for an upload in parts")
	}
	defer func() {
		if err != nil {
			// Parts take room until the upload is called off.
			actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			_, _ = c.do(actx, "DELETE", key, url.Values{"uploadId": {up.ID}}, nil, 0)
		}
	}()
	type part struct {
		Number int    `xml:"PartNumber"`
		ETag   string `xml:"ETag"`
	}
	list := struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []part   `xml:"Part"`
	}{}
	step := partSizeFor(size, c.partSize)
	for at, n := int64(0), 1; at < size; at, n = at+step, n+1 {
		length := min(step, size-at)
		q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {up.ID}}
		for try := 1; ; try++ {
			a, err = c.do(ctx, "PUT", key, q, io.NewSectionReader(f, at, length), length)
			if err == nil {
				break
			}
			if try == partTries || ctx.Err() != nil || errCode(err) != codeUnreachable || errors.Is(err, errStalled) {
				return fmt.Errorf("part %d: %w", n, err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(try) * c.pause):
			}
		}
		tag := a.header.Get("ETag")
		if tag == "" {
			return fmt.Errorf("part %d: the storage didn't confirm it", n)
		}
		list.Parts = append(list.Parts, part{n, tag})
	}
	body, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	a, err = c.do(ctx, "POST", key, url.Values{"uploadId": {up.ID}}, bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	// Putting the parts together can fail after the answer has begun.
	var res struct {
		XMLName xml.Name
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	if xml.Unmarshal(a.body, &res) == nil && res.XMLName.Local == "Error" {
		return &targetError{code: codeUnreachable, msg: "the storage couldn't put the parts together", err: fmt.Errorf("%s: %s", res.Code, res.Message)}
	}
	return nil
}

type s3Version struct {
	Key          string    `xml:"Key"`
	ID           string    `xml:"VersionId"`
	Latest       bool      `xml:"IsLatest"`
	LastModified time.Time `xml:"LastModified"`
	Size         int64     `xml:"Size"`
	marker       bool
}

// versions calls each with every version and delete marker of the keys that
// start with prefix, page by page.
func (c *s3Client) versions(ctx context.Context, prefix string, each func([]s3Version) error) error {
	keyMarker, idMarker := "", ""
	for {
		q := url.Values{"versions": {""}, "prefix": {prefix}}
		if keyMarker != "" {
			q.Set("key-marker", keyMarker)
			if idMarker != "" {
				q.Set("version-id-marker", idMarker)
			}
		}
		a, err := c.do(ctx, "GET", "", q, nil, 0)
		if err != nil {
			return err
		}
		var page struct {
			Versions  []s3Version `xml:"Version"`
			Markers   []s3Version `xml:"DeleteMarker"`
			Truncated bool        `xml:"IsTruncated"`
			NextKey   string      `xml:"NextKeyMarker"`
			NextID    string      `xml:"NextVersionIdMarker"`
		}
		if err := xml.Unmarshal(a.body, &page); err != nil {
			return fmt.Errorf("unreadable list of versions: %w", err)
		}
		for i := range page.Markers {
			page.Markers[i].marker = true
		}
		if err := each(append(page.Versions, page.Markers...)); err != nil {
			return err
		}
		if !page.Truncated || page.NextKey == "" || page.NextKey == keyMarker && page.NextID == idMarker {
			return nil
		}
		keyMarker, idMarker = page.NextKey, page.NextID
	}
}

func (c *s3Client) deleteVersion(ctx context.Context, v s3Version) error {
	_, err := c.do(ctx, "DELETE", v.Key, url.Values{"versionId": {v.ID}}, nil, 0)
	if errors.Is(err, errNotThere) {
		return nil
	}
	return err
}

// deleteVersions removes every version of a file, its delete markers last:
// without them an old version would be back in sight.
func (c *s3Client) deleteVersions(ctx context.Context, name string) error {
	var all []s3Version
	if err := c.versions(ctx, c.key(name), func(vs []s3Version) error {
		for _, v := range vs {
			if v.Key == c.key(name) {
				all = append(all, v)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return c.deleteAll(ctx, all)
}

func (c *s3Client) deleteAll(ctx context.Context, all []s3Version) error {
	for _, markers := range []bool{false, true} {
		for _, v := range all {
			if v.marker == markers {
				if err := c.deleteVersion(ctx, v); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (c *s3Client) sweep(ctx context.Context, due func(string, time.Time) bool) (removed int, size int64, err error) {
	hidden := map[string][]s3Version{}
	err = c.versions(ctx, c.cfg.Prefix, func(vs []s3Version) error {
		for _, v := range vs {
			hidden[v.Key] = append(hidden[v.Key], v)
		}
		return nil
	})
	var te *targetError
	if err != nil && (errCode(err) != codeUnreachable || errors.As(err, &te) && strings.Contains(err.Error(), "NotImplemented")) {
		// No versions here (Cloudflare R2), or the key may not list them.
		err, hidden = nil, nil
	}
	if err != nil {
		return 0, 0, err
	}
	for key, vs := range hidden {
		var at time.Time
		var bytes int64
		for _, v := range vs {
			if v.Latest && v.marker {
				at = v.LastModified
			}
			bytes += v.Size
		}
		if at.IsZero() || !due(strings.TrimPrefix(key, c.cfg.Prefix), at) {
			continue
		}
		if err := c.deleteAll(ctx, vs); err != nil {
			return removed, size, err
		}
		removed, size = removed+1, size+bytes
	}
	return removed, size, c.dropUploads(ctx)
}

// dropUploads calls off uploads that a kill broke off.
func (c *s3Client) dropUploads(ctx context.Context) error {
	a, err := c.do(ctx, "GET", "", url.Values{"uploads": {""}, "prefix": {c.cfg.Prefix}}, nil, 0)
	if err != nil {
		return nil // not every storage, or key, lists them
	}
	var list struct {
		Uploads []struct {
			Key string    `xml:"Key"`
			ID  string    `xml:"UploadId"`
			At  time.Time `xml:"Initiated"`
		} `xml:"Upload"`
	}
	if xml.Unmarshal(a.body, &list) != nil {
		return nil
	}
	for _, u := range list.Uploads {
		name := strings.TrimPrefix(u.Key, c.cfg.Prefix)
		if !isBackupName(name) || u.At.IsZero() || c.now().Sub(u.At) < oldUploadAge {
			continue
		}
		if _, err := c.do(ctx, "DELETE", u.Key, url.Values{"uploadId": {u.ID}}, nil, 0); err != nil && !errors.Is(err, errNotThere) {
			return err
		}
	}
	return nil
}

// isBackupName reports whether a name in a storage location is one of ours:
// <kind>/<run>/<file>.pfyb.
func isBackupName(name string) bool {
	parts := strings.Split(name, "/")
	return len(parts) == 3 && Kind(parts[0]).valid() && runIDRe.MatchString(parts[1]) && strings.HasSuffix(parts[2], ".pfyb")
}
