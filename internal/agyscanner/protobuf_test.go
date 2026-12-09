package agyscanner

import (
	"encoding/binary"
	"testing"
	"time"
)

// Protobuf wire encoding helpers used by tests to construct deterministic
// Antigravity gen_metadata, steps.metadata, and trajectory_metadata_blob fixtures.

func pbAppendVarintField(dst []byte, fieldNum uint64, v uint64) []byte {
	dst = binary.AppendUvarint(dst, (fieldNum<<3)|0)
	return binary.AppendUvarint(dst, v)
}

func pbAppendBytesField(dst []byte, fieldNum uint64, b []byte) []byte {
	dst = binary.AppendUvarint(dst, (fieldNum<<3)|2)
	dst = binary.AppendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

func pbAppendStringField(dst []byte, fieldNum uint64, s string) []byte {
	return pbAppendBytesField(dst, fieldNum, []byte(s))
}

func pbAppendFixed64Field(dst []byte, fieldNum uint64, v uint64) []byte {
	dst = binary.AppendUvarint(dst, (fieldNum<<3)|1)
	return binary.LittleEndian.AppendUint64(dst, v)
}

func pbAppendFixed32Field(dst []byte, fieldNum uint64, v uint32) []byte {
	dst = binary.AppendUvarint(dst, (fieldNum<<3)|5)
	return binary.LittleEndian.AppendUint32(dst, v)
}

func pbEncodePackedVarints(vals ...uint64) []byte {
	var out []byte
	for _, v := range vals {
		out = binary.AppendUvarint(out, v)
	}
	return out
}

func pbEncodeDuration(sec int64, nanos int32) []byte {
	var out []byte
	if sec != 0 {
		out = pbAppendVarintField(out, 1, uint64(sec))
	}
	if nanos != 0 {
		out = pbAppendVarintField(out, 2, uint64(int64(nanos)))
	}
	return out
}

func pbEncodeTimestamp(t time.Time) []byte {
	var out []byte
	out = pbAppendVarintField(out, 1, uint64(t.Unix()))
	if ns := t.Nanosecond(); ns != 0 {
		out = pbAppendVarintField(out, 2, uint64(ns))
	}
	return out
}

func pbEncodeMapEntry(k, v string) []byte {
	var out []byte
	out = pbAppendStringField(out, 1, k)
	out = pbAppendStringField(out, 2, v)
	return out
}

type pbGenMetaSpec struct {
	stepIndices    []int
	unpackedSteps  bool
	inputTokens    int
	outputTokens   int
	cacheRead      int
	d11Sec         int64
	d11Nanos       int32
	d12Sec         int64
	d12Nanos       int32
	responseModel  string
	displayName    string
	metadataMap    map[string]string
	includeUnknown bool
}

func pbBuildGenMetadata(spec pbGenMetaSpec) []byte {
	var usage []byte
	if spec.inputTokens > 0 {
		usage = pbAppendVarintField(usage, 2, uint64(spec.inputTokens))
	}
	if spec.outputTokens > 0 {
		usage = pbAppendVarintField(usage, 3, uint64(spec.outputTokens))
	}
	if spec.cacheRead > 0 {
		usage = pbAppendVarintField(usage, 5, uint64(spec.cacheRead))
	}

	var chatModel []byte
	if len(usage) > 0 {
		chatModel = pbAppendBytesField(chatModel, 4, usage)
	}
	if spec.d11Sec != 0 || spec.d11Nanos != 0 {
		chatModel = pbAppendBytesField(chatModel, 11, pbEncodeDuration(spec.d11Sec, spec.d11Nanos))
	}
	if spec.d12Sec != 0 || spec.d12Nanos != 0 {
		chatModel = pbAppendBytesField(chatModel, 12, pbEncodeDuration(spec.d12Sec, spec.d12Nanos))
	}
	if spec.responseModel != "" {
		chatModel = pbAppendStringField(chatModel, 19, spec.responseModel)
	}
	for k, v := range spec.metadataMap {
		chatModel = pbAppendBytesField(chatModel, 20, pbEncodeMapEntry(k, v))
	}
	if spec.displayName != "" {
		chatModel = pbAppendStringField(chatModel, 21, spec.displayName)
	}
	if spec.includeUnknown {
		chatModel = pbAppendVarintField(chatModel, 3, 1535)
		chatModel = pbAppendFixed64Field(chatModel, 99, 0xdeadbeefcafebabe)
		chatModel = pbAppendFixed32Field(chatModel, 98, 0x12345678)
		chatModel = pbAppendStringField(chatModel, 97, "ignored-payload")
	}

	var top []byte
	top = pbAppendBytesField(top, 1, chatModel)
	if len(spec.stepIndices) > 0 {
		if spec.unpackedSteps {
			for _, si := range spec.stepIndices {
				top = pbAppendVarintField(top, 2, uint64(si))
			}
		} else {
			vals := make([]uint64, len(spec.stepIndices))
			for i, si := range spec.stepIndices {
				vals[i] = uint64(si)
			}
			top = pbAppendBytesField(top, 2, pbEncodePackedVarints(vals...))
		}
	}
	if spec.includeUnknown {
		top = pbAppendVarintField(top, 4, 1)
		top = pbAppendFixed64Field(top, 88, 42)
	}
	return top
}

func pbBuildStepMetadata(ts time.Time) []byte {
	var out []byte
	out = pbAppendBytesField(out, 1, pbEncodeTimestamp(ts))
	out = pbAppendVarintField(out, 3, 99)
	return out
}

func pbBuildTrajectoryMetadataBlob(workspaceField7, workspaceField1_1 string) []byte {
	var out []byte
	if workspaceField1_1 != "" {
		inner := pbAppendStringField(nil, 1, workspaceField1_1)
		out = pbAppendBytesField(out, 1, inner)
	}
	if workspaceField7 != "" {
		out = pbAppendStringField(out, 7, workspaceField7)
	}
	return out
}

func TestDecodeGenMetadataFull(t *testing.T) {
	blob := pbBuildGenMetadata(pbGenMetaSpec{
		stepIndices:   []int{4, 5, 6},
		inputTokens:   11611,
		outputTokens:  351,
		cacheRead:     12540,
		d11Sec:        5,
		d11Nanos:      2000000, // 5002ms
		d12Sec:        2,
		d12Nanos:      31700000, // 2031.7ms
		responseModel: "gemini-3.8-flash-n",
		displayName:   "Gemini 3.8 Flash (Medium)",
		metadataMap: map[string]string{
			"model_enum":      "MODEL_PLACEHOLDER_M319",
			"cascade_id":      "conv-abc",
			"root_cascade_id": "conv-root",
		},
		includeUnknown: true,
	})

	gm, err := decodeGenMetadata(blob)
	if err != nil {
		t.Fatalf("decodeGenMetadata: %v", err)
	}
	if len(gm.StepIndices) != 3 || gm.StepIndices[0] != 4 || gm.StepIndices[2] != 6 {
		t.Errorf("StepIndices = %v, want [4 5 6]", gm.StepIndices)
	}
	if gm.InputTokens != 11611 || gm.OutputTokens != 351 || gm.CacheReadTokens != 12540 {
		t.Errorf("tokens = (%d, %d, %d), want (11611, 351, 12540)", gm.InputTokens, gm.OutputTokens, gm.CacheReadTokens)
	}
	// 5s + 2ms + 2s + 31.7ms = 7033.7ms -> 7033ms
	if gm.DurationMS != 7033 {
		t.Errorf("DurationMS = %d, want 7033", gm.DurationMS)
	}
	if gm.ResponseModel != "gemini-3.8-flash-n" {
		t.Errorf("ResponseModel = %q, want gemini-3.8-flash-n", gm.ResponseModel)
	}
	if gm.ModelDisplayName != "Gemini 3.8 Flash (Medium)" {
		t.Errorf("ModelDisplayName = %q, want Gemini 3.8 Flash (Medium)", gm.ModelDisplayName)
	}
	if gm.ModelEnum != "MODEL_PLACEHOLDER_M319" {
		t.Errorf("ModelEnum = %q, want MODEL_PLACEHOLDER_M319", gm.ModelEnum)
	}
	if gm.RootCascadeID != "conv-root" {
		t.Errorf("RootCascadeID = %q, want conv-root", gm.RootCascadeID)
	}
}

func TestDecodeGenMetadataDurationNanoCarry(t *testing.T) {
	// 0s + 600_000ns (0.6ms) + 0s + 600_000ns (0.6ms) = 1.2ms -> 1ms
	blob := pbBuildGenMetadata(pbGenMetaSpec{
		stepIndices:  []int{1},
		inputTokens:  10,
		outputTokens: 5,
		d11Nanos:     600_000,
		d12Nanos:     600_000,
	})
	gm, err := decodeGenMetadata(blob)
	if err != nil {
		t.Fatalf("decodeGenMetadata: %v", err)
	}
	if gm.DurationMS != 1 {
		t.Errorf("DurationMS = %d, want 1 (sub-ms carry)", gm.DurationMS)
	}
}

func TestDecodeGenMetadataUnpackedStepIndices(t *testing.T) {
	blob := pbBuildGenMetadata(pbGenMetaSpec{
		stepIndices:   []int{9, 10},
		unpackedSteps: true,
		inputTokens:   100,
		outputTokens:  20,
	})
	gm, err := decodeGenMetadata(blob)
	if err != nil {
		t.Fatalf("decodeGenMetadata: %v", err)
	}
	if len(gm.StepIndices) != 2 || gm.StepIndices[0] != 9 || gm.StepIndices[1] != 10 {
		t.Errorf("StepIndices = %v, want [9 10]", gm.StepIndices)
	}
}

func TestDecodeGenMetadataMalformed(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"truncated varint", []byte{0x80}},
		{"length exceeds buffer", []byte{0x0a, 0x7f, 0x01, 0x02}},
		{"invalid wire type 6", []byte{(1 << 3) | 6}},
		{"truncated fixed64", []byte{(1 << 3) | 1, 0x01, 0x02}},
		{"truncated fixed32", []byte{(1 << 3) | 5, 0x01}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeGenMetadata(tc.data); err == nil {
				t.Errorf("expected error for malformed protobuf %q, got nil", tc.name)
			}
		})
	}
}

func TestDecodeStepTimestamp(t *testing.T) {
	want := time.Date(2026, 12, 7, 2, 27, 24, 602330000, time.UTC)
	blob := pbBuildStepMetadata(want)
	got, ok := decodeStepTimestamp(blob)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Missing field 1 -> ok=false
	if _, ok := decodeStepTimestamp(pbAppendVarintField(nil, 3, 123)); ok {
		t.Errorf("expected ok=false when field 1 is absent")
	}

	// Malformed bytes -> ok=false
	if _, ok := decodeStepTimestamp([]byte{0x0a, 0x7f}); ok {
		t.Errorf("expected ok=false for malformed bytes")
	}
}

func TestDecodeTrajectoryWorkspace(t *testing.T) {
	if got := decodeTrajectoryWorkspace(pbBuildTrajectoryMetadataBlob("file:///Users/c/token", "")); got != "/Users/c/token" {
		t.Errorf("field 7: got %q, want /Users/c/token", got)
	}
	if got := decodeTrajectoryWorkspace(pbBuildTrajectoryMetadataBlob("", "file:///Users/c/my%20project")); got != "/Users/c/my project" {
		t.Errorf("field 1.1 fallback: got %q, want /Users/c/my project", got)
	}
	if got := decodeTrajectoryWorkspace(nil); got != "" {
		t.Errorf("nil input: got %q, want empty", got)
	}
}
