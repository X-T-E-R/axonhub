package httpclient

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func encodeStreamingZstd(t *testing.T, body, dictionary []byte) []byte {
	t.Helper()
	var output bytes.Buffer
	options := []zstd.EOption{zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true)}
	if dictionary != nil {
		options = append(options, zstd.WithEncoderDictRaw(0, dictionary))
	}
	encoder, err := zstd.NewWriter(&output, options...)
	require.NoError(t, err)
	_, err = encoder.Write(body)
	require.NoError(t, err)
	require.NoError(t, encoder.Close())
	return output.Bytes()
}

func TestZstdWholeBufferPreservesUnknownSizeAndConcatenatedFrames(t *testing.T) {
	body := bytes.Repeat([]byte("synthetic opaque input \x00 \xff 9007199254740993 "), 8192)
	frame := encodeStreamingZstd(t, body, nil)
	var header zstd.Header
	require.NoError(t, header.Decode(frame))
	require.False(t, header.HasFCS)
	for _, encoded := range [][]byte{frame, append(bytes.Clone(frame), frame...)} {
		request := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(encoded))
		request.Header.Set("Content-Encoding", "zstd")
		actual, err := ReadRequestBody(request)
		require.NoError(t, err)
		expected := body
		if len(encoded) == 2*len(frame) {
			expected = bytes.Repeat(body, 2)
		}
		require.Equal(t, expected, actual)
		require.Empty(t, request.Header.Get("Content-Encoding"))
	}
}

func TestZstdWholeBufferDecodedLimitUnknownSizeAndCumulative(t *testing.T) {
	// Unknown FCS must remain bounded, not just frames announcing their size.
	tooLarge := encodeStreamingZstd(t, bytes.Repeat([]byte("x"), httpRequestBodyReadLimit+1), nil)
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, encoder.Close()) })
	part := encoder.EncodeAll(bytes.Repeat([]byte("y"), 20<<20), nil)
	for name, encoded := range map[string][]byte{
		"unknown_size":      tooLarge,
		"cumulative_frames": bytes.Repeat(part, 5),
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(encoded))
			request.Header.Set("Content-Encoding", "zstd")
			actual, err := ReadRequestBody(request)
			require.ErrorIs(t, err, ErrHTTPRequestBodyTooLarge)
			require.Nil(t, actual)
			require.Equal(t, "zstd", request.Header.Get("Content-Encoding"))
		})
	}
}

func TestZstdWholeBufferSmallOutputLimitRetainsWindowAllowance(t *testing.T) {
	// A large advertised window is valid when the actual output fits the limit.
	frame := encodeStreamingZstd(t, []byte("small"), nil)
	actual, err := decodeZstdRequestBody(frame, 5)
	require.NoError(t, err)
	require.Equal(t, []byte("small"), actual)
	_, err = decodeZstdRequestBody(frame, 4)
	require.ErrorIs(t, err, ErrHTTPRequestBodyTooLarge)
}

func TestDictionaryWholeBufferUnknownSizeAndIsolation(t *testing.T) {
	for _, dictionary := range [][]byte{[]byte("first synthetic scope"), []byte("second synthetic scope")} {
		body := bytes.Repeat(dictionary, 8192)
		frame := encodeStreamingZstd(t, body, dictionary)
		hash := sha256.Sum256(dictionary)
		encoded := append(bytes.Clone(requestDictionaryMagic[:]), hash[:]...)
		encoded = append(encoded, frame...)
		request := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(encoded))
		request.Header.Set("Content-Encoding", "dcz")
		actual, err := ReadRequestBodyWithDictionary(request, func(key [sha256.Size]byte) ([]byte, bool) {
			return dictionary, key == hash
		})
		require.NoError(t, err)
		require.Equal(t, body, actual)
		_, err = decodeDictionaryRequest(encoded, func([sha256.Size]byte) ([]byte, bool) {
			return nil, false
		})
		require.True(t, errors.Is(err, ErrRequestDictionaryMissing))
	}
}

func TestReadRequestBody_LargePayloadAbove32MiBAndSingleSegmentZstd(t *testing.T) {
	const size = 52 << 20 // 52 MiB (> previous 32 MiB limit, <= 96 MiB limit)
	payload := bytes.Repeat([]byte("v"), size)

	// 1) Raw identity payload > 32 MiB succeeds.
	rawReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(payload))
	gotRaw, err := ReadRequestBody(rawReq)
	require.NoError(t, err)
	require.Len(t, gotRaw, size)

	// 2) Single-segment zstd frame > 32 MiB (WindowSize == 52 MiB) succeeds.
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithSingleSegment(true))
	require.NoError(t, err)
	zstdFrame := enc.EncodeAll(payload, nil)
	require.NoError(t, enc.Close())

	var header zstd.Header
	require.NoError(t, header.Decode(zstdFrame))
	require.True(t, header.SingleSegment)
	require.True(t, header.HasFCS)
	require.Equal(t, uint64(size), header.FrameContentSize)

	zstdReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(zstdFrame))
	zstdReq.Header.Set("Content-Encoding", "zstd")
	gotZstd, err := ReadRequestBody(zstdReq)
	require.NoError(t, err)
	require.Len(t, gotZstd, size)
	require.Empty(t, zstdReq.Header.Get("Content-Encoding"))

	// 2b) Non-single-segment zstd frame with 64 MiB window (> old 32 MiB window cap) succeeds.
	var winBuf bytes.Buffer
	winEnc, err := zstd.NewWriter(&winBuf, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(64<<20))
	require.NoError(t, err)
	_, err = winEnc.Write(payload[:1<<20])
	require.NoError(t, err)
	require.NoError(t, winEnc.Close())

	var winHeader zstd.Header
	require.NoError(t, winHeader.Decode(winBuf.Bytes()))
	require.False(t, winHeader.SingleSegment)
	require.Equal(t, uint64(64<<20), winHeader.WindowSize)

	winReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(winBuf.Bytes()))
	winReq.Header.Set("Content-Encoding", "zstd")
	gotWin, err := ReadRequestBody(winReq)
	require.NoError(t, err)
	require.Len(t, gotWin, 1<<20)

	// 3) Single-segment DCZ frame > 32 MiB succeeds.
	dict := []byte("synthetic large dcz dictionary")
	hash := sha256.Sum256(dict)
	dczEnc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true), zstd.WithSingleSegment(true), zstd.WithEncoderDictRaw(0, dict))
	require.NoError(t, err)
	dczFrame := dczEnc.EncodeAll(payload, nil)
	require.NoError(t, dczEnc.Close())

	dczWire := make([]byte, 0, len(requestDictionaryMagic)+sha256.Size+len(dczFrame))
	dczWire = append(dczWire, requestDictionaryMagic[:]...)
	dczWire = append(dczWire, hash[:]...)
	dczWire = append(dczWire, dczFrame...)

	dczReq := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(dczWire))
	dczReq.Header.Set("Content-Encoding", "dcz")
	gotDCZ, err := ReadRequestBodyWithDictionary(dczReq, func(key [sha256.Size]byte) ([]byte, bool) {
		return dict, key == hash
	})
	require.NoError(t, err)
	require.Len(t, gotDCZ, size)
	require.Empty(t, dczReq.Header.Get("Content-Encoding"))
}
