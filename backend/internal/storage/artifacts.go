// Package storage is the durable home for the files a trial hands off.
//
// Artifacts are addressed by (threadID, nodeID, filename). Locally they live
// in <WORKSPACE_ROOT>/artifacts/<thread>/<node>/<filename>; with S3_BUCKET
// set they go to s3://<bucket>/<thread>/<node>/<filename> instead, so the API
// and any number of runners can share them without sharing a disk.
//
// S3 settings come from the usual AWS sources (AWS_* env vars, profile,
// instance role). S3_ENDPOINT_URL points it at an S3-compatible server such
// as MinIO.
package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// ErrNotFound is returned by Download for an artifact that doesn't exist.
var ErrNotFound = errors.New("artifact not found")

// Info describes one stored artifact.
type Info struct {
	ThreadID     string `json:"thread_id"`
	NodeID       string `json:"node_id"`
	Filename     string `json:"filename"`
	Size         int64  `json:"size"`
	LastModified string `json:"last_modified"`
}

type Store interface {
	// Upload stores an artifact, replacing any with the same name, and
	// returns its URL.
	Upload(ctx context.Context, threadID, nodeID, filename string, content []byte) (string, error)
	// Download returns an artifact's bytes, or an error wrapping ErrNotFound.
	Download(ctx context.Context, threadID, nodeID, filename string) ([]byte, error)
	// List returns a thread's artifacts (one node's when nodeID isn't ""),
	// sorted by node then filename.
	List(ctx context.Context, threadID, nodeID string) ([]Info, error)
	// URL is where a client can fetch the artifact from.
	URL(ctx context.Context, threadID, nodeID, filename string) (string, error)
	// RedirectDownloads says whether the API should redirect downloads to
	// URL instead of streaming the bytes itself.
	RedirectDownloads() bool
}

// checkPart rejects anything that could step outside its directory or key
// prefix.
func checkPart(name, value string) error {
	if value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\\x00") {
		return fmt.Errorf("invalid artifact %s: %q", name, value)
	}
	return nil
}

func checkKey(threadID, nodeID, filename string) error {
	return errors.Join(checkPart("thread_id", threadID), checkPart("node_id", nodeID), checkPart("filename", filename))
}

// APIPath is the API route that serves an artifact.
func APIPath(threadID, nodeID, filename string) string {
	return fmt.Sprintf("/workflows/%s/artifacts/%s/%s",
		url.PathEscape(threadID), url.PathEscape(nodeID), url.PathEscape(filename))
}

// FromEnv returns the S3 store when S3_BUCKET is set, else the local one.
func FromEnv(ctx context.Context) (Store, error) {
	if bucket := os.Getenv("S3_BUCKET"); bucket != "" {
		return NewS3Store(ctx, bucket)
	}
	return NewLocalStore(""), nil
}

// ── local disk ───────────────────────────────────────────────────────────

type LocalStore struct {
	Root string
}

// NewLocalStore stores under root, or under $WORKSPACE_ROOT/artifacts (the
// system temp dir when unset) when root is "".
func NewLocalStore(root string) *LocalStore {
	if root == "" {
		base := os.Getenv("WORKSPACE_ROOT")
		if base == "" {
			base = os.TempDir()
		}
		root = filepath.Join(base, "artifacts")
	}
	return &LocalStore{Root: root}
}

func (s *LocalStore) RedirectDownloads() bool { return false }

func (s *LocalStore) path(threadID, nodeID, filename string) (string, error) {
	if err := checkKey(threadID, nodeID, filename); err != nil {
		return "", err
	}
	return filepath.Join(s.Root, threadID, nodeID, filename), nil
}

func (s *LocalStore) Upload(ctx context.Context, threadID, nodeID, filename string, content []byte) (string, error) {
	path, err := s.path(threadID, nodeID, filename)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	// Write then rename, so a reader never sees a half-written file.
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return s.URL(ctx, threadID, nodeID, filename)
}

func (s *LocalStore) Download(_ context.Context, threadID, nodeID, filename string) ([]byte, error) {
	path, err := s.path(threadID, nodeID, filename)
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s/%s/%s", ErrNotFound, threadID, nodeID, filename)
	}
	return content, err
}

func (s *LocalStore) List(_ context.Context, threadID, nodeID string) ([]Info, error) {
	if err := checkPart("thread_id", threadID); err != nil {
		return nil, err
	}
	runDir := filepath.Join(s.Root, threadID)
	var nodes []string
	if nodeID != "" {
		if err := checkPart("node_id", nodeID); err != nil {
			return nil, err
		}
		nodes = []string{nodeID}
	} else if entries, err := os.ReadDir(runDir); err == nil {
		for _, e := range entries {
			nodes = append(nodes, e.Name())
		}
	}

	items := []Info{}
	for _, node := range nodes {
		entries, err := os.ReadDir(filepath.Join(runDir, node))
		if err != nil {
			continue
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() || strings.Contains(e.Name(), ".tmp-") {
				continue
			}
			items = append(items, Info{
				ThreadID:     threadID,
				NodeID:       node,
				Filename:     e.Name(),
				Size:         info.Size(),
				LastModified: info.ModTime().UTC().Format(time.RFC3339Nano),
			})
		}
	}
	return items, nil
}

func (s *LocalStore) URL(_ context.Context, threadID, nodeID, filename string) (string, error) {
	if err := checkKey(threadID, nodeID, filename); err != nil {
		return "", err
	}
	return APIPath(threadID, nodeID, filename), nil
}

// ── S3 ───────────────────────────────────────────────────────────────────

// s3API is the part of *s3.Client the store uses, so tests can fake it.
type s3API interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

type presignAPI interface {
	PresignGetObject(context.Context, *s3.GetObjectInput, ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

type S3Store struct {
	Bucket    string
	URLExpiry time.Duration
	client    s3API
	presign   presignAPI
}

// NewS3Store builds a store from the default AWS configuration, honoring
// S3_ENDPOINT_URL.
func NewS3Store(ctx context.Context, bucket string) (*S3Store, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint := os.Getenv("S3_ENDPOINT_URL"); endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = true // MinIO and most S3-compatible servers
		}
	})
	return &S3Store{Bucket: bucket, URLExpiry: time.Hour, client: client, presign: s3.NewPresignClient(client)}, nil
}

func (s *S3Store) RedirectDownloads() bool { return true }

func (s *S3Store) key(threadID, nodeID, filename string) (string, error) {
	if err := checkKey(threadID, nodeID, filename); err != nil {
		return "", err
	}
	return threadID + "/" + nodeID + "/" + filename, nil
}

func (s *S3Store) Upload(ctx context.Context, threadID, nodeID, filename string, content []byte) (string, error) {
	key, err := s.key(threadID, nodeID, filename)
	if err != nil {
		return "", err
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.Bucket, Key: &key, Body: bytes.NewReader(content)})
	if err != nil {
		return "", err
	}
	return "s3://" + s.Bucket + "/" + key, nil
}

func (s *S3Store) Download(ctx context.Context, threadID, nodeID, filename string) ([]byte, error) {
	key, err := s.key(threadID, nodeID, filename)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key})
	if isNotFound(err) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(out.Body)
}

// Exists reports whether the artifact is stored.
func (s *S3Store) Exists(ctx context.Context, threadID, nodeID, filename string) (bool, error) {
	key, err := s.key(threadID, nodeID, filename)
	if err != nil {
		return false, err
	}
	_, err = s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.Bucket, Key: &key})
	if isNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *S3Store) List(ctx context.Context, threadID, nodeID string) ([]Info, error) {
	if err := checkPart("thread_id", threadID); err != nil {
		return nil, err
	}
	prefix := threadID + "/"
	if nodeID != "" {
		if err := checkPart("node_id", nodeID); err != nil {
			return nil, err
		}
		prefix += nodeID + "/"
	}
	items := []Info{}
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.Bucket, Prefix: &prefix})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Contents {
			parts := strings.Split(aws.ToString(obj.Key), "/")
			if len(parts) != 3 {
				continue
			}
			modified := ""
			if obj.LastModified != nil {
				modified = obj.LastModified.UTC().Format(time.RFC3339Nano)
			}
			items = append(items, Info{
				ThreadID:     threadID,
				NodeID:       parts[1],
				Filename:     parts[2],
				Size:         aws.ToInt64(obj.Size),
				LastModified: modified,
			})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].NodeID != items[j].NodeID {
			return items[i].NodeID < items[j].NodeID
		}
		return items[i].Filename < items[j].Filename
	})
	return items, nil
}

// URL is a presigned GET URL, valid for URLExpiry.
func (s *S3Store) URL(ctx context.Context, threadID, nodeID, filename string) (string, error) {
	key, err := s.key(threadID, nodeID, filename)
	if err != nil {
		return "", err
	}
	req, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key},
		s3.WithPresignExpires(s.URLExpiry))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

func isNotFound(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "404", "NoSuchKey", "NotFound":
		return true
	}
	return false
}
