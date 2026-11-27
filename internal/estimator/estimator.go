// Package estimator estimates per-GPU VRAM for a model placement, using
// gpustack/gguf-parser-go (MIT). See docs/MVP-SPEC.md §6.3.
//
// Checked on the dev machine (Vulkan build b11393): Ministral 14B Q5_K_M at
// 8k context estimates 9.95 GiB and used ~10.2 GiB; split 60/40 over two
// GPUs it estimates 6.0 + 4.25 GiB and used 6.1 + 4.2 GiB.
package estimator

import (
	"context"
	"fmt"
	"sort"
	"strings"

	gguf "github.com/gpustack/gguf-parser-go"
)

// Request describes one model on one or more GPUs.
type Request struct {
	Model     string `json:"model"`
	MMProj    string `json:"mmproj"` // vision projector, "" for none
	Ctx       int    `json:"ctx"`
	KVType    string `json:"kvType"`  // common K/V type ("" = f16)
	KVTypeK   string `json:"kvTypeK"` // optional key-cache type override
	KVTypeV   string `json:"kvTypeV"` // optional value-cache type override
	FlashAttn bool   `json:"flashAttn"`
	// Split is the share per GPU in percent, in --device order (e.g. 60,40).
	// Empty or one entry means a single GPU.
	Split []int `json:"split"`
}

// Result is the estimate.
type Result struct {
	PerGPUMiB   []int  `json:"perGPUMiB"` // in --device order
	RAMMiB      int    `json:"ramMiB"`
	Arch        string `json:"arch"`
	Name        string `json:"name"`
	MaxCtx      int    `json:"maxCtx"` // model's trained context length
	Layers      int    `json:"layers"`
	ExpertCount int    `json:"expertCount"` // number of experts; zero for dense models
	FullOnGPU   bool   `json:"fullOnGPU"`
	Parameters  string `json:"parameters"` // e.g. "14.05 B"
	Type        string `json:"type"`       // model | projector | adapter | imatrix
	Quant       string `json:"quant"`      // e.g. "Q4_K_M"
}

// overheadMiB covers the backend context and driver allocations the parser
// doesn't model; the estimate came out ~200 MiB low per GPU in testing.
const overheadMiB = 256

// Info reads only what the library list shows (name, arch, max context).
func Info(path string) (Result, error) {
	f, err := gguf.ParseGGUFFile(path, gguf.SkipLargeMetadata(), gguf.UseMMap())
	if err != nil {
		return Result{}, err
	}
	a := f.Architecture()
	md := f.Metadata()
	return Result{
		Arch: a.Architecture, Name: md.Name, MaxCtx: int(a.MaximumContextLength),
		Layers: int(a.BlockCount), ExpertCount: int(a.ExpertCount), Parameters: md.Parameters.String(),
		Type: a.Type, Quant: quantLabel(f),
	}, nil
}

func kvType(s string) (gguf.GGMLType, error) {
	switch strings.ToLower(s) {
	case "", "f16":
		return gguf.GGMLTypeF16, nil
	case "q8_0":
		return gguf.GGMLTypeQ8_0, nil
	case "q4_0":
		return gguf.GGMLTypeQ4_0, nil
	case "q4_1":
		return gguf.GGMLTypeQ4_1, nil
	case "q5_0":
		return gguf.GGMLTypeQ5_0, nil
	case "q5_1":
		return gguf.GGMLTypeQ5_1, nil
	case "bf16":
		return gguf.GGMLTypeBF16, nil
	case "f32":
		return gguf.GGMLTypeF32, nil
	}
	return 0, fmt.Errorf("unknown KV cache type %q", s)
}

// EstimateHF sizes a model on Hugging Face without downloading it: the
// parser reads just the GGUF headers with HTTP range requests (all shards
// when file is the first of a split set). One GPU, f16 KV, flash attention.
func EstimateHF(ctx context.Context, repo, file string, ctxSize int) (Result, error) {
	f, err := gguf.ParseGGUFFileFromHuggingFace(ctx, repo, file, gguf.SkipLargeMetadata())
	if err != nil {
		return Result{}, err
	}
	return remoteResult(f, ctxSize), nil
}

// EstimateURL sizes a single-file model at a URL (e.g. a signed link for a
// gated model). No credentials are sent: the parser adds its auth header to
// every request, redirects included, so it is never given a token.
func EstimateURL(ctx context.Context, rawURL string, ctxSize int) (Result, error) {
	f, err := gguf.ParseGGUFFileRemote(ctx, rawURL, gguf.SkipLargeMetadata())
	if err != nil {
		return Result{}, err
	}
	return remoteResult(f, ctxSize), nil
}

func remoteResult(f *gguf.GGUFFile, ctxSize int) Result {
	a := f.Architecture()
	if ctxSize <= 0 || (a.MaximumContextLength > 0 && ctxSize > int(a.MaximumContextLength)) {
		ctxSize = min(8192, max(int(a.MaximumContextLength), 512))
	}
	e := f.EstimateLLaMACppRun(gguf.WithParallelSize(1), gguf.WithFlashAttention(),
		gguf.WithLLaMACppContextSize(int32(ctxSize)))
	s := e.SummarizeItem(true, 0, 0)
	out := Result{
		Arch: a.Architecture, Name: f.Metadata().Name, MaxCtx: int(a.MaximumContextLength),
		Layers: int(a.BlockCount), ExpertCount: int(a.ExpertCount), Parameters: f.Metadata().Parameters.String(), Type: a.Type,
		Quant: quantLabel(f), FullOnGPU: s.FullOffloaded,
	}
	for _, v := range s.VRAMs {
		out.PerGPUMiB = append(out.PerGPUMiB, int(uint64(v.NonUMA)>>20)+overheadMiB)
	}
	return out
}

// Estimate runs the parser's llama.cpp estimate for a full GPU offload.
func Estimate(r Request) (Result, error) {
	f, err := gguf.ParseGGUFFile(r.Model, gguf.SkipLargeMetadata(), gguf.UseMMap())
	if err != nil {
		return Result{}, err
	}
	kvK, kvV := r.KVTypeK, r.KVTypeV
	if kvK == "" {
		kvK = r.KVType
	}
	if kvV == "" {
		kvV = r.KVType
	}
	kt, err := kvType(kvK)
	if err != nil {
		return Result{}, err
	}
	vt, err := kvType(kvV)
	if err != nil {
		return Result{}, err
	}
	opts := []gguf.GGUFRunEstimateOption{
		gguf.WithParallelSize(1),
		gguf.WithLLaMACppCacheKeyType(kt),
		gguf.WithLLaMACppCacheValueType(vt),
	}
	if r.Ctx > 0 {
		opts = append(opts, gguf.WithLLaMACppContextSize(int32(r.Ctx)))
	}
	if r.FlashAttn {
		opts = append(opts, gguf.WithFlashAttention())
	}
	if len(r.Split) > 1 {
		// The parser wants cumulative fractions: 60,40 -> 0.6,1.0.
		total := 0
		for _, s := range r.Split {
			total += s
		}
		if total <= 0 {
			return Result{}, fmt.Errorf("split adds up to %d", total)
		}
		var cum, acc float64
		fr := make([]float64, len(r.Split))
		for i, s := range r.Split {
			acc += float64(s)
			cum = acc / float64(total)
			fr[i] = cum
		}
		opts = append(opts, gguf.WithTensorSplitFraction(fr))
	}
	if r.MMProj != "" {
		pf, err := gguf.ParseGGUFFile(r.MMProj, gguf.SkipLargeMetadata(), gguf.UseMMap())
		if err != nil {
			return Result{}, fmt.Errorf("mmproj: %w", err)
		}
		// The projector runs with the model's flash-attention setting. Without
		// it, gguf-parser charges the vision encoder's full attention score
		// matrix: 5.4 GiB for Qwen3.8-27B's qwen3vl_merger, where llama.cpp
		// with -fa on reserves about 1.2 GiB (#130).
		var prjOpts []gguf.GGUFRunEstimateOption
		if r.FlashAttn {
			prjOpts = append(prjOpts, gguf.WithFlashAttention())
		}
		prj := pf.EstimateLLaMACppRun(prjOpts...)
		opts = append(opts, gguf.WithLLaMACppProjector(&prj))
	}

	e := f.EstimateLLaMACppRun(opts...)
	s := e.SummarizeItem(true, 0, 0)
	a := f.Architecture()
	out := Result{
		RAMMiB: int(uint64(s.RAM.NonUMA) >> 20), Arch: a.Architecture, Name: f.Metadata().Name,
		MaxCtx: int(a.MaximumContextLength), Layers: int(a.BlockCount), FullOnGPU: s.FullOffloaded,
		Parameters: f.Metadata().Parameters.String(), Type: a.Type, Quant: quantLabel(f),
	}
	for _, v := range s.VRAMs {
		out.PerGPUMiB = append(out.PerGPUMiB, int(uint64(v.NonUMA)>>20)+overheadMiB)
	}
	return out, nil
}

// quantLabel names a model's quantisation. It is the file's own label
// (general.file_type, e.g. "Q4_K_M") when that matches the tensor type
// holding most of the weights. Some files declare one type but store most
// weights in another: Unsloth's Inkling-2-Mini UD-Q4_K_XL says Q8_0, yet
// 10.7 of its 16.4 GiB are NVFP4 experts. Then the label comes from the
// tensors instead, e.g. "NVFP4 + Q8_0".
func quantLabel(f *gguf.GGUFFile) string {
	bytes := map[string]uint64{}
	for _, t := range f.TensorInfos {
		if t.Type == gguf.GGMLTypeF32 {
			continue // norms and biases, never "the" quantisation
		}
		bytes[t.Type.String()] += t.Bytes()
	}
	return mixLabel(f.Metadata().FileTypeDescriptor, bytes)
}

// mixLabel is quantLabel's rule, kept pure for tests. A second type is named
// when it holds at least a fifth of the weight bytes.
func mixLabel(declared string, bytes map[string]uint64) string {
	var total uint64
	types := make([]string, 0, len(bytes))
	for t, b := range bytes {
		if b == 0 {
			continue
		}
		total += b
		types = append(types, t)
	}
	if total == 0 {
		return declared
	}
	sort.Slice(types, func(i, j int) bool {
		if bytes[types[i]] != bytes[types[j]] {
			return bytes[types[i]] > bytes[types[j]]
		}
		return types[i] < types[j]
	})
	top := types[0]
	if declared != "" && quantFamily(declared) == quantFamily(top) {
		// Q4_K_M over mostly Q4_K, IQ3_M over mostly IQ3_S, IQ2_M over IQ2_S.
		return declared
	}
	if len(types) > 1 && bytes[types[1]]*5 >= total {
		return top + " + " + types[1]
	}
	return top
}

// quantFamily is a type's name up to its bit width: "IQ3_M" and "IQ3_S" ->
// "IQ3", "Q4_K_M" and "Q4_K" -> "Q4", "Q8_0" -> "Q8", "NVFP4" -> "NVFP4".
// llama.cpp's mixes (K-quant _S/_M/_L, IQ _M/_XS) store most weights in a
// type of the same family, so a family match means the file's label is right.
func quantFamily(s string) string {
	s = strings.ToUpper(s)
	for i, r := range s {
		if r >= '0' && r <= '9' {
			j := i
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			return s[:j]
		}
	}
	return s
}

// ExpertLayers returns a model's layer count and the MiB of expert weights
// in each layer (MoE "_exps" tensors), so callers can work out how much VRAM
// keeping N layers' experts on the CPU (llama.cpp -ncmoe/--n-cpu-moe) saves.
// Dense models return 0 MiB per layer.
func ExpertLayers(path string) (layers, perLayerMiB int, err error) {
	f, err := gguf.ParseGGUFFile(path, gguf.SkipLargeMetadata(), gguf.UseMMap())
	if err != nil {
		return 0, 0, err
	}
	layers = int(f.Architecture().BlockCount)
	var exps uint64
	for _, t := range f.TensorInfos {
		if strings.Contains(t.Name, "_exps") {
			exps += t.Bytes()
		}
	}
	if layers == 0 || exps == 0 {
		return layers, 0, nil
	}
	// Round down: claiming a little less is freed keeps the fit check cautious.
	return layers, int(exps / uint64(layers) >> 20), nil
}
