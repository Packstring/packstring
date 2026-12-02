package tune

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	// MaxMeanKLD is the largest acceptable divergence from the current model.
	MaxMeanKLD = 0.02
	// MinTop1AgreementPercent keeps at least 95% of the reference decisions.
	MinTop1AgreementPercent = 95.0
	MaxSoakSlowdownPercent  = 10.0
)

type KLDMeasurement struct {
	MeanKLD     float64 `json:"meanKld"`
	Top1Percent float64 `json:"top1Percent"`
}

var (
	meanKLDRE = regexp.MustCompile(`(?im)\bmean\s+kld\s*[:=]\s*([0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)`)
	top1RE    = regexp.MustCompile(`(?im)\bsame\s+top[- ]?p\s*[:=]\s*([0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)\s*(%?)`)
)

// ParseKLDOutput accepts the punctuation and case used by llama-perplexity
// releases, while also accepting a fractional agreement for older builds.
func ParseKLDOutput(text string) (KLDMeasurement, error) {
	meanMatch := meanKLDRE.FindStringSubmatch(text)
	topMatch := top1RE.FindStringSubmatch(text)
	if len(meanMatch) == 0 || len(topMatch) == 0 {
		return KLDMeasurement{}, errors.New("llama-perplexity output has no mean KLD and top-1 agreement")
	}
	mean, err := strconv.ParseFloat(meanMatch[1], 64)
	if err != nil || math.IsNaN(mean) || math.IsInf(mean, 0) {
		return KLDMeasurement{}, errors.New("mean KLD is not a finite number")
	}
	top, err := strconv.ParseFloat(topMatch[1], 64)
	if err != nil || math.IsNaN(top) || math.IsInf(top, 0) {
		return KLDMeasurement{}, errors.New("top-1 agreement is not a finite number")
	}
	if topMatch[2] == "" && top <= 1 {
		top *= 100
	}
	return KLDMeasurement{MeanKLD: mean, Top1Percent: top}, nil
}

func KLDPass(measurement KLDMeasurement) bool {
	return measurement.MeanKLD <= MaxMeanKLD && measurement.Top1Percent >= MinTop1AgreementPercent
}

// BuildNeedlePrompt places one code word among repeatable plain-text filler.
// The final question is outside the filler so it cannot reveal the answer.
func BuildNeedlePrompt(tokens int, needle string, depth float64) string {
	if tokens < 80 {
		tokens = 80
	}
	if depth < 0 {
		depth = 0
	}
	if depth > 1 {
		depth = 1
	}
	unit := "Packstring context probe. The workshop notes describe a calm process, careful measurements, and useful details about tools, rooms, weather, maps, gardens, trains, and evening light. "
	// The filler sentence is about 30 tokens; 40 per repeat keeps the
	// prompt under the target so it fits the context being tested.
	repeats := maxInt(1, tokens/40)
	insert := int(math.Round(float64(repeats) * depth))
	if insert > repeats {
		insert = repeats
	}
	fillerBefore := strings.Repeat(unit, insert)
	fillerAfter := strings.Repeat(unit, repeats-insert)
	return fillerBefore + "Remember this code word: " + strings.TrimSpace(needle) + ".\n" + fillerAfter + "What was the code word? Answer with the code word only."
}

func CheckNeedleReply(reply, needle string) bool {
	needle = strings.TrimSpace(needle)
	return needle != "" && strings.Contains(strings.ToLower(reply), strings.ToLower(needle))
}

// SlowdownPercent compares the median of the last third with the first third.
// Positive values mean the final runs are slower.
func SlowdownPercent(generationTokS []float64) float64 {
	if len(generationTokS) < 3 {
		return 0
	}
	third := len(generationTokS) / 3
	if third == 0 {
		return 0
	}
	first := medianCopy(generationTokS[:third])
	last := medianCopy(generationTokS[len(generationTokS)-third:])
	if first <= 0 {
		return 0
	}
	return (first - last) / first * 100
}

func SlowdownFails(generationTokS []float64) bool {
	return SlowdownPercent(generationTokS) > MaxSoakSlowdownPercent
}

// PredictionErrorPercent reports measured gain relative to the gain predicted
// during the search. A positive value means the final check was better.
func PredictionErrorPercent(predictedGain, measuredGain float64) float64 {
	if predictedGain == 0 || math.IsNaN(predictedGain) || math.IsInf(predictedGain, 0) {
		return 0
	}
	return (measuredGain - predictedGain) / math.Abs(predictedGain) * 100
}

func medianCopy(values []float64) float64 {
	copyOf := append([]float64(nil), values...)
	// Insertion sort keeps this helper tiny and avoids changing callers' slices.
	for i := 1; i < len(copyOf); i++ {
		for j := i; j > 0 && copyOf[j] < copyOf[j-1]; j-- {
			copyOf[j], copyOf[j-1] = copyOf[j-1], copyOf[j]
		}
	}
	middle := len(copyOf) / 2
	if len(copyOf)%2 == 0 {
		return (copyOf[middle-1] + copyOf[middle]) / 2
	}
	return copyOf[middle]
}
