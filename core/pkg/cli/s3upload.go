package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
)

// s3Upload uploads every file under a directory with SigV4-signed requests,
// so a deploy script needs neither the AWS CLI nor an open bucket. The
// credentials, region and endpoint come from the environment the pipeline
// gives a deploy command (AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY,
// AWS_SESSION_TOKEN, AWS_REGION, AWS_ENDPOINT_URL).
func s3Upload(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || !strings.HasPrefix(args[1], "s3://") {
		fmt.Fprintf(stderr, "usage: %s s3 upload <dir> s3://<bucket>/<prefix>\n", prog)
		return exitUsage
	}
	dir := args[0]
	bucket, prefix, _ := strings.Cut(strings.TrimPrefix(args[1], "s3://"), "/")
	if bucket == "" {
		return fail(stderr, exitUsage, errors.New("the destination needs a bucket: s3://<bucket>/<prefix>"))
	}
	c := s3ClientFromEnv()
	if c.Creds.AccessKeyID == "" {
		return fail(stderr, exitErr, errors.New("no AWS credentials in the environment (AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY)"))
	}
	if err := c.HeadBucket(ctx, bucket); err != nil {
		if awsapi.IsNotFound(err) {
			return fail(stderr, exitErr, fmt.Errorf("bucket %s does not exist: run the infrastructure pipeline for this environment first", bucket))
		}
		return fail(stderr, exitErr, err)
	}
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		key := path.Join(prefix, filepath.ToSlash(rel))
		ct := mime.TypeByExtension(filepath.Ext(p))
		if ct == "" {
			ct = "application/octet-stream"
		}
		if err := c.PutObject(ctx, bucket, key, ct, raw); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		fmt.Fprintf(stdout, "uploaded s3://%s/%s (%d bytes)\n", bucket, key, len(raw))
		n++
		return nil
	})
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	if n == 0 {
		return fail(stderr, exitErr, fmt.Errorf("no files under %s", dir))
	}
	fmt.Fprintf(stdout, "%d files uploaded to s3://%s/%s\n", n, bucket, prefix)
	return exitOK
}

func s3ClientFromEnv() *awsapi.Client {
	ep := os.Getenv("AWS_ENDPOINT_URL")
	if ep == "" {
		ep = os.Getenv("TF_VAR_aws_endpoint")
	}
	region := os.Getenv("AWS_REGION")
	if region == "" {
		region = os.Getenv("AWS_DEFAULT_REGION")
	}
	return &awsapi.Client{Endpoint: ep, Region: region, Creds: awsapi.Credentials{AccessKeyID: os.Getenv("AWS_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY"), SessionToken: os.Getenv("AWS_SESSION_TOKEN")}}
}
