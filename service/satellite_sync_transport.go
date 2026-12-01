package service

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
)

var ErrSatelliteSyncBodyTooLarge = errors.New("satellite sync body exceeds limit")

// EncodeSatelliteSyncBody compresses background replication, never the relay
// request path. Signatures continue to cover the original JSON bytes so older
// peers and HTTP transports that automatically decompress remain compatible.
func EncodeSatelliteSyncBody(body []byte) ([]byte, error) {
	if int64(len(body)) > SatelliteSyncBodyLimit {
		return nil, ErrSatelliteSyncBodyTooLarge
	}
	var compressed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(body); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if int64(compressed.Len()) > SatelliteSyncBodyLimit {
		return nil, ErrSatelliteSyncBodyTooLarge
	}
	return compressed.Bytes(), nil
}

// DecodeSatelliteSyncBody bounds both wire and expanded sizes. The admission
// credential is checked before calling this for an incoming request.
func DecodeSatelliteSyncBody(body []byte, encoding string) ([]byte, error) {
	if int64(len(body)) > SatelliteSyncBodyLimit {
		return nil, ErrSatelliteSyncBodyTooLarge
	}
	if encoding == "" || encoding == "identity" {
		return body, nil
	}
	if encoding != "gzip" {
		return nil, errors.New("unsupported satellite sync encoding")
	}
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	decoded, err := io.ReadAll(io.LimitReader(reader, SatelliteSyncBodyLimit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(decoded)) > SatelliteSyncBodyLimit {
		return nil, ErrSatelliteSyncBodyTooLarge
	}
	return decoded, nil
}
