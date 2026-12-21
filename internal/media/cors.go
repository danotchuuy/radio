package media

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Browsers send uploads straight to the bucket, which is a different origin
// from the site, so the bucket must carry a CORS rule that allows them.
// Without it the browser blocks the PUT before it leaves.

// uploadCORSRules is the bucket policy for uploads from origin. The upload
// link itself is the credential, so any request header is allowed.
func uploadCORSRules(origin string) []types.CORSRule {
	return []types.CORSRule{{
		AllowedOrigins: []string{origin},
		AllowedMethods: []string{"PUT"},
		AllowedHeaders: []string{"*"},
		ExposeHeaders:  []string{"ETag"},
		MaxAgeSeconds:  aws.Int32(3600),
	}}
}

// siteOrigin is the scheme and host of the public base URL.
func siteOrigin(publicBaseURL string) (string, error) {
	u, err := url.Parse(publicBaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("PUBLIC_BASE_URL %q is not an absolute URL", publicBaseURL)
	}
	return u.Scheme + "://" + u.Host, nil
}

// SetUploadCORS replaces the bucket's CORS policy with the one uploads need
// and returns the origin it allowed. The storage credentials must be allowed
// to change bucket settings; an object-only R2 token is refused.
func (m *Module) SetUploadCORS(ctx context.Context) (string, error) {
	origin, err := siteOrigin(m.d.Cfg.PublicBaseURL)
	if err != nil {
		return "", err
	}
	s, ok := m.storage.(*s3Storage)
	if !ok {
		return "", errors.New("storage is not configured: set R2_ENDPOINT, R2_ACCESS_KEY_ID, R2_SECRET_ACCESS_KEY and R2_BUCKET")
	}
	_, err = s.client.PutBucketCors(ctx, &s3.PutBucketCorsInput{
		Bucket:            aws.String(s.bucket),
		CORSConfiguration: &types.CORSConfiguration{CORSRules: uploadCORSRules(origin)},
	})
	if err != nil {
		return "", fmt.Errorf("set bucket CORS policy: %w", err)
	}
	return origin, nil
}
