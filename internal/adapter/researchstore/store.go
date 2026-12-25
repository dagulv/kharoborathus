// Package researchstore stores immutable research artifacts.
package researchstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

const Limit = 8 << 20

var invalid = errors.New("invalid research object")
var keyPattern = regexp.MustCompile("^v1/sessions/[0-9a-f-]{36}/(evidence|input|draft|manifest)/[0-9a-f]{64}$")

func Hash(b []byte) string               { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func Key(id, kind, digest string) string { return "v1/sessions/" + id + "/" + kind + "/" + digest }

type Config struct {
	Backend, Root, Endpoint, Region, Bucket, Prefix, Access, Secret string
	HTTPClient                                                      *http.Client
}
type Store struct {
	root           *os.Root
	client         *s3.Client
	bucket, prefix string
}

func New(c Config) (*Store, error) {
	if c.Backend == "fs" {
		if !filepath.IsAbs(c.Root) || c.Root == "/" {
			return nil, invalid
		}
		if err := os.MkdirAll(c.Root, 0700); err != nil {
			return nil, err
		}
		info, err := os.Lstat(c.Root)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, invalid
		}
		root, err := os.OpenRoot(c.Root)
		return &Store{root: root}, err
	}
	u, err := url.Parse(c.Endpoint)
	if c.Backend != "s3" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || c.Access == "" || c.Secret == "" || c.Region == "" || c.Bucket == "" || !regexp.MustCompile("^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$").MatchString(c.Prefix) {
		return nil, invalid
	}
	if c.HTTPClient == nil {
		c.HTTPClient = &http.Client{}
	} else {
		clone := *c.HTTPClient
		c.HTTPClient = &clone
	}
	c.HTTPClient.Timeout = 30 * time.Second
	c.HTTPClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cli := s3.New(s3.Options{BaseEndpoint: &c.Endpoint, Region: c.Region, UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider(c.Access, c.Secret, ""), HTTPClient: c.HTTPClient, RetryMaxAttempts: 3, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired})
	return &Store{client: cli, bucket: c.Bucket, prefix: c.Prefix + "/"}, nil
}
func (s *Store) Close() {
	if s.root != nil {
		s.root.Close()
	}
}
func (s *Store) Ready(ctx context.Context) error {
	if s.root != nil {
		_, e := s.root.Stat(".")
		return e
	}
	_, e := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + ".ready")})
	return normalize(e, true)
}
func normalize(e error, ready bool) error {
	var status interface{ HTTPStatusCode() int }
	if errors.As(e, &status) && status.HTTPStatusCode() == 404 {
		if ready {
			return nil
		}
		return os.ErrNotExist
	}
	return e
}
func (s *Store) Open(ctx context.Context, k string) ([]byte, error) {
	if !keyPattern.MatchString(k) {
		return nil, invalid
	}
	var rd io.ReadCloser
	if s.root != nil {
		f, e := s.root.Open(k)
		if e != nil {
			return nil, e
		}
		rd = f
	} else {
		res, e := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + k)})
		if e != nil {
			return nil, normalize(e, false)
		}
		rd = res.Body
	}
	defer rd.Close()
	b, e := io.ReadAll(io.LimitReader(rd, Limit+1))
	if e != nil {
		return nil, e
	}
	if len(b) > Limit || !strings.HasSuffix(k, "/"+Hash(b)) {
		return nil, invalid
	}
	return b, nil
}
func (s *Store) Stat(ctx context.Context, k string) (int, error) {
	b, e := s.Open(ctx, k)
	return len(b), e
}
func (s *Store) Put(ctx context.Context, k string, b []byte) error {
	if len(b) > Limit || !keyPattern.MatchString(k) || !strings.HasSuffix(k, "/"+Hash(b)) {
		return invalid
	}
	if _, e := s.Stat(ctx, k); !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if s.root != nil {
		dir := path.Dir(k)
		if e := s.root.MkdirAll(dir, 0700); e != nil {
			return e
		}
		tmp := dir + "/" + uuid.NewString()
		f, e := s.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		defer s.root.Remove(tmp)
		_, e = f.Write(b)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		if e = s.root.Link(tmp, k); e != nil && !errors.Is(e, os.ErrExist) {
			return e
		}
		d, e := s.root.Open(dir)
		if e != nil {
			return e
		}
		defer d.Close()
		if e = d.Sync(); e != nil {
			return e
		}
	} else {
		_, e := s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: aws.String(s.prefix + k), Body: bytes.NewReader(b), ContentType: aws.String("application/json")})
		if e != nil {
			return e
		}
	}
	_, e := s.Stat(ctx, k)
	return e
}
