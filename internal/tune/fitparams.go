package tune

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// FitParams is the small subset of llama-fit-params output needed to seed a
// tune. The parser intentionally accepts labels and punctuation around the
// flags: the output is not a stable public format yet.
type FitParams struct {
	TensorSplit    []int
	MainGPU        int
	OverrideTensor []string
}

var fitFlagRE = regexp.MustCompile(`(?i)(?:^|\s)(-ts|--tensor-split|-mg|--main-gpu|-ot|--override-tensor)\s*(?:=|\s)\s*("[^"]*"|'[^']*'|[^\s]+)`)

// ParseFitParams is defensive by design. A partial answer is not an error;
// callers can keep the fields they understand and fall back for the rest.
func ParseFitParams(text string) FitParams {
	var out FitParams
	out.MainGPU = -1
	for _, m := range fitFlagRE.FindAllStringSubmatch(text, -1) {
		value := strings.Trim(strings.TrimSpace(m[2]), `"'`)
		switch strings.ToLower(m[1]) {
		case "-ts", "--tensor-split":
			var ok = true
			var fractions []float64
			for _, p := range strings.Split(value, ",") {
				n, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
				if err != nil || n <= 0 {
					ok = false
					break
				}
				fractions = append(fractions, n)
			}
			if ok {
				total := 0.0
				for _, n := range fractions {
					total += n
				}
				if total <= 1.01 {
					total = 1
				}
				for _, n := range fractions {
					out.TensorSplit = append(out.TensorSplit, int(math.Round(n/total*100)))
				}
			}
			if !ok || len(out.TensorSplit) == 0 {
				out.TensorSplit = nil
			}
		case "-mg", "--main-gpu":
			out.MainGPU, _ = strconv.Atoi(value)
		case "-ot", "--override-tensor":
			if value != "" && !strings.ContainsAny(value, "\"'\r\n") {
				out.OverrideTensor = strings.Split(value, ";")
			}
		}
	}
	return out
}
