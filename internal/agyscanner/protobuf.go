package agyscanner

import (
	"encoding/binary"
	"errors"
	"net/url"
	"strings"
	"time"
)

var errMalformedProtobuf = errors.New("malformed protobuf wire data")

// decodedGenMetadata holds the fields extracted from Antigravity's
// gen_metadata.data protobuf blob.
type decodedGenMetadata struct {
	StepIndices      []int
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	DurationMS       int64
	ResponseModel    string
	ModelDisplayName string
	ModelEnum        string
	CascadeID        string
	RootCascadeID    string
}

// walkProtoFields iterates over protobuf wire-encoded fields in buf with zero
// external dependencies. Only wire types 0 (varint), 1 (fixed64), 2 (bytes),
// and 5 (fixed32) are valid in proto3; any truncation or invalid tag returns
// errMalformedProtobuf.
func walkProtoFields(buf []byte, fn func(fieldNum uint64, wireType uint8, varint uint64, data []byte) error) error {
	pos := 0
	for pos < len(buf) {
		tag, n := binary.Uvarint(buf[pos:])
		if n <= 0 {
			return errMalformedProtobuf
		}
		pos += n

		fieldNum := tag >> 3
		wireType := uint8(tag & 7)
		if fieldNum == 0 {
			return errMalformedProtobuf
		}

		switch wireType {
		case 0: // varint
			v, vn := binary.Uvarint(buf[pos:])
			if vn <= 0 {
				return errMalformedProtobuf
			}
			pos += vn
			if err := fn(fieldNum, 0, v, nil); err != nil {
				return err
			}
		case 1: // 64-bit
			if len(buf)-pos < 8 {
				return errMalformedProtobuf
			}
			b := buf[pos : pos+8]
			pos += 8
			if err := fn(fieldNum, 1, 0, b); err != nil {
				return err
			}
		case 2: // length-delimited
			ln, lnBytes := binary.Uvarint(buf[pos:])
			if lnBytes <= 0 {
				return errMalformedProtobuf
			}
			pos += lnBytes
			if ln > uint64(len(buf)-pos) {
				return errMalformedProtobuf
			}
			b := buf[pos : pos+int(ln)]
			pos += int(ln)
			if err := fn(fieldNum, 2, 0, b); err != nil {
				return err
			}
		case 5: // 32-bit
			if len(buf)-pos < 4 {
				return errMalformedProtobuf
			}
			b := buf[pos : pos+4]
			pos += 4
			if err := fn(fieldNum, 5, 0, b); err != nil {
				return err
			}
		default:
			return errMalformedProtobuf
		}
	}
	return nil
}

// decodeGenMetadata decodes one gen_metadata.data protobuf message:
//   - field 1 (message): chat_model
//   - field 4 (message): usage (2=input, 3=output, 5=cache_read)
//   - field 11 (Duration): TTFT duration (1=seconds, 2=nanos)
//   - field 12 (Duration): streaming duration (1=seconds, 2=nanos)
//   - field 19 (string): response_model
//   - field 20 (repeated map entry): 1=key, 2=value (model_enum, cascade_id, root_cascade_id)
//   - field 21 (string): model_display_name
//   - field 2 (packed or repeated varints): step_indices
func decodeGenMetadata(data []byte) (decodedGenMetadata, error) {
	var out decodedGenMetadata
	var d11Sec, d11Nanos, d12Sec, d12Nanos int64

	err := walkProtoFields(data, func(fieldNum uint64, wireType uint8, varint uint64, b []byte) error {
		switch fieldNum {
		case 1: // chat_model
			if wireType != 2 {
				return nil
			}
			return walkProtoFields(b, func(cf uint64, cwt uint8, _ uint64, cb []byte) error {
				if cwt != 2 {
					return nil
				}
				switch cf {
				case 4: // usage
					return walkProtoFields(cb, func(uf uint64, uwt uint8, uv uint64, _ []byte) error {
						if uwt != 0 {
							return nil
						}
						switch uf {
						case 2:
							out.InputTokens = int(uv)
						case 3:
							out.OutputTokens = int(uv)
						case 5:
							out.CacheReadTokens = int(uv)
						}
						return nil
					})
				case 11: // TTFT duration
					s, ns, err := decodeProtoDuration(cb)
					if err != nil {
						return err
					}
					d11Sec, d11Nanos = s, ns
				case 12: // streaming duration
					s, ns, err := decodeProtoDuration(cb)
					if err != nil {
						return err
					}
					d12Sec, d12Nanos = s, ns
				case 19: // response_model
					out.ResponseModel = string(cb)
				case 20: // metadata map<string, string> entry
					k, v, err := decodeProtoMapEntry(cb)
					if err != nil {
						return err
					}
					switch k {
					case "model_enum":
						out.ModelEnum = v
					case "cascade_id":
						out.CascadeID = v
					case "root_cascade_id":
						out.RootCascadeID = v
					}
				case 21: // model_display_name
					out.ModelDisplayName = string(cb)
				}
				return nil
			})
		case 2: // step_indices
			switch wireType {
			case 2: // packed varints
				pos := 0
				for pos < len(b) {
					v, n := binary.Uvarint(b[pos:])
					if n <= 0 {
						return errMalformedProtobuf
					}
					pos += n
					out.StepIndices = append(out.StepIndices, int(v))
				}
			case 0: // unpacked repeated varint
				out.StepIndices = append(out.StepIndices, int(varint))
			}
		}
		return nil
	})
	if err != nil {
		return decodedGenMetadata{}, err
	}

	totalSec := d11Sec + d12Sec
	totalNanos := d11Nanos + d12Nanos
	if totalSec > 0 || totalNanos > 0 {
		out.DurationMS = totalSec*1000 + totalNanos/1_000_000
	}
	return out, nil
}

func decodeProtoDuration(data []byte) (sec int64, nanos int64, err error) {
	err = walkProtoFields(data, func(fieldNum uint64, wireType uint8, varint uint64, _ []byte) error {
		if wireType != 0 {
			return nil
		}
		switch fieldNum {
		case 1:
			sec = int64(varint)
		case 2:
			nanos = int64(varint)
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if sec < 0 {
		sec = 0
	}
	if nanos < 0 {
		nanos = 0
	}
	return sec, nanos, nil
}

func decodeProtoMapEntry(data []byte) (key, val string, err error) {
	err = walkProtoFields(data, func(fieldNum uint64, wireType uint8, _ uint64, b []byte) error {
		if wireType != 2 {
			return nil
		}
		switch fieldNum {
		case 1:
			key = string(b)
		case 2:
			val = string(b)
		}
		return nil
	})
	return key, val, err
}

// decodeStepTimestamp extracts field 1 (google.protobuf.Timestamp: 1=seconds,
// 2=nanos) from a steps.metadata blob as a UTC time.Time.
func decodeStepTimestamp(data []byte) (time.Time, bool) {
	if len(data) == 0 {
		return time.Time{}, false
	}
	var sec, nanos int64
	var found bool

	err := walkProtoFields(data, func(fieldNum uint64, wireType uint8, _ uint64, b []byte) error {
		if fieldNum != 1 || wireType != 2 {
			return nil
		}
		return walkProtoFields(b, func(tf uint64, twt uint8, tv uint64, _ []byte) error {
			if twt != 0 {
				return nil
			}
			switch tf {
			case 1:
				sec = int64(tv)
				found = true
			case 2:
				nanos = int64(tv)
			}
			return nil
		})
	})
	if err != nil || !found || sec <= 0 {
		return time.Time{}, false
	}
	if nanos < 0 {
		nanos = 0
	}
	return time.Unix(sec, nanos).UTC(), true
}

// decodeTrajectoryWorkspace extracts the workspace filesystem path from
// trajectory_metadata_blob.data (preferring field 7, falling back to field 1.1).
func decodeTrajectoryWorkspace(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	var uriField7, uriField11 string
	err := walkProtoFields(data, func(fieldNum uint64, wireType uint8, _ uint64, b []byte) error {
		if wireType != 2 {
			return nil
		}
		switch fieldNum {
		case 7:
			uriField7 = string(b)
		case 1:
			_ = walkProtoFields(b, func(sf uint64, swt uint8, _ uint64, sb []byte) error {
				if sf == 1 && swt == 2 && uriField11 == "" {
					uriField11 = string(sb)
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return ""
	}
	raw := uriField7
	if raw == "" {
		raw = uriField11
	}
	return fileURIToPath(raw)
}

func fileURIToPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.HasPrefix(raw, "file://") {
		return raw
	}
	if u, err := url.Parse(raw); err == nil && u.Path != "" {
		return u.Path
	}
	trimmed := strings.TrimPrefix(raw, "file://")
	if unescaped, err := url.PathUnescape(trimmed); err == nil {
		return unescaped
	}
	return trimmed
}
