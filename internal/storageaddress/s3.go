// Package storageaddress encodes adapter metadata in opaque storage addresses.
package storageaddress

import "strings"

const s3Prefix = "s3-bucket\x00"

// S3Store encodes the bucket separately from the service identity so moves can
// compare bucket names across provider profiles.
func S3Store(bucket, service string) string {
	return s3Prefix + bucket + "\x00" + service
}

// SameS3Bucket reports whether both store identities declare the same bucket name.
func SameS3Bucket(a, b string) bool {
	bucket := s3Bucket(a)
	return bucket != "" && bucket == s3Bucket(b)
}

func s3Bucket(store string) string {
	encoded, ok := strings.CutPrefix(store, s3Prefix)
	if !ok {
		return ""
	}
	bucket, _, found := strings.Cut(encoded, "\x00")
	if !found {
		return ""
	}
	return bucket
}
