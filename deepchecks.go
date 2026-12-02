package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/procs"
	"github.com/packstring/packstring/internal/tune"
)

var errPerplexityMissing = errors.New("llama-perplexity is not installed beside llama-server")

func runDeepKLD(ctx context.Context, binary string, base lanes.Cmd, env []string, current, candidate tune.Candidate, supports map[string]bool) (tune.KLDMeasurement, error) {
	perplexity := library.Sibling(binary, "llama-perplexity")
	if perplexity == "" {
		return tune.KLDMeasurement{}, errPerplexityMissing
	}
	root, err := os.UserCacheDir()
	if err != nil || root == "" {
		root = os.TempDir()
	}
	dir := filepath.Join(root, "Packstring", "deep-tune")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tune.KLDMeasurement{}, fmt.Errorf("create deep tune cache: %w", err)
	}
	corpus, err := os.CreateTemp(dir, "corpus-*.txt")
	if err != nil {
		return tune.KLDMeasurement{}, err
	}
	corpusPath := corpus.Name()
	defer os.Remove(corpusPath)
	defer corpus.Close()
	if _, err := corpus.WriteString(tune.DeepCorpus()); err != nil {
		return tune.KLDMeasurement{}, err
	}
	if err := corpus.Close(); err != nil {
		return tune.KLDMeasurement{}, err
	}
	logits, err := os.CreateTemp(dir, "kld-*.bin")
	if err != nil {
		return tune.KLDMeasurement{}, err
	}
	logitsPath := logits.Name()
	defer os.Remove(logitsPath)
	if err := logits.Close(); err != nil {
		return tune.KLDMeasurement{}, err
	}
	// llama-perplexity writes the logits file itself; an empty placeholder can
	// make older builds refuse to overwrite it.
	if err := os.Remove(logitsPath); err != nil {
		return tune.KLDMeasurement{}, err
	}
	if _, err := runPerplexity(ctx, perplexity, base, env, current, supports, corpusPath, "--kl-divergence-base", logitsPath); err != nil {
		return tune.KLDMeasurement{}, err
	}
	output, err := runPerplexity(ctx, perplexity, base, env, candidate, supports, corpusPath, "--kl-divergence", logitsPath)
	if err != nil {
		return tune.KLDMeasurement{}, err
	}
	return tune.ParseKLDOutput(output)
}

func runPerplexity(ctx context.Context, binary string, base lanes.Cmd, env []string, candidate tune.Candidate, supports map[string]bool, corpus, mode, logits string) (string, error) {
	drop := map[string]bool{"--port": true, "-p": true, "--fit": true, "-fit": true, "-c": true, "--ctx-size": true}
	for flag := range tunedFlags {
		drop[flag] = true
	}
	args := stripArgs(base.Args, drop)
	if base.Model != "" && !hasArg(args, "-m", "--model") {
		args = append(args, "-m", base.Model)
	}
	args = append(args, "-f", corpus)
	serverCandidate := candidate
	args = append(args, tune.RenderSupported(serverCandidate, supports)...)
	args = append(args, mode, logits)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), env...)
	procs.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", fmt.Errorf("llama-perplexity: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func hasArg(args []string, names ...string) bool {
	for _, arg := range args {
		for _, name := range names {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				return true
			}
		}
	}
	return false
}

func randomDeepNeedle(rng *rand.Rand) string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	for i := 0; i < 6; i++ {
		b.WriteByte(letters[rng.Intn(len(letters))])
	}
	return b.String()
}

func runDeepNeedle(ctx context.Context, runner *llamaTuneRunner, candidate tune.Candidate, contextSize int, rng *rand.Rand) (DeepNeedleCheck, error) {
	word := randomDeepNeedle(rng)
	check := DeepNeedleCheck{Passed: true, ProposedContext: contextSize}
	for _, item := range []struct {
		depth int
		at    float64
	}{
		{10, 0.10}, {50, 0.50}, {90, 0.90},
	} {
		output, err := runner.Needle(ctx, candidate, contextSize, word, item.at)
		row := DeepNeedleResult{Depth: item.depth, Context: contextSize}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return DeepNeedleCheck{}, ctxErr
			}
			row.Error = err.Error()
		} else {
			row.Passed = tune.CheckNeedleReply(output, word)
			if !row.Passed {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return DeepNeedleCheck{}, ctxErr
				}
				row.Error = "reply did not contain the code word"
			}
		}
		if !row.Passed {
			check.Passed = false
		}
		check.Proposed = append(check.Proposed, row)
	}
	return check, nil
}

func runDeepNeedleAt(ctx context.Context, runner *llamaTuneRunner, candidate tune.Candidate, contextSize int, rng *rand.Rand) ([]DeepNeedleResult, bool, error) {
	check, err := runDeepNeedle(ctx, runner, candidate, contextSize, rng)
	return check.Proposed, check.Passed, err
}

func runDeepSoak(ctx context.Context, runner *llamaTuneRunner, candidate tune.Candidate, profile tune.WorkloadProfile, minutes int) (DeepSoakCheck, error) {
	check := DeepSoakCheck{Passed: true, Minutes: minutes}
	if minutes <= 0 {
		return check, nil
	}
	lowest := make([]int, len(runner.targets))
	for i := range lowest {
		lowest[i] = -1
	}
	deadline := time.Now().Add(time.Duration(minutes) * time.Minute)
	for {
		if err := ctx.Err(); err != nil {
			return DeepSoakCheck{}, err
		}
		run, err := runner.RunProfile(ctx, candidate, profile, check.Runs)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return DeepSoakCheck{}, ctxErr
			}
			check.Errors = append(check.Errors, err.Error())
			check.Passed = false
			break
		}
		if ok, reason := tune.QualityCheck(run.Output); !ok {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return DeepSoakCheck{}, ctxErr
			}
			check.Errors = append(check.Errors, reason)
			check.Passed = false
			break
		}
		check.Runs++
		check.GenerationTokS = append(check.GenerationTokS, run.GenerationTokS)
		for i, free := range run.VRAMMiB {
			if free > 0 && (lowest[i] < 0 || free < lowest[i]) {
				lowest[i] = free
			}
		}
		if time.Now().After(deadline) {
			break
		}
	}
	for _, value := range lowest {
		if value < 0 {
			value = 0
		}
		check.LowestFreeVRAMMiB = append(check.LowestFreeVRAMMiB, value)
	}
	check.SlowdownPercent = tune.SlowdownPercent(check.GenerationTokS)
	check.SlowsDown = tune.SlowdownFails(check.GenerationTokS)
	return check, nil
}

func deepConfirm(ctx context.Context, runner *llamaTuneRunner, current, final tune.Candidate, profile tune.WorkloadProfile, predictedGain float64, toolGate bool, rng *rand.Rand) (DeepConfirmCheck, error) {
	order := []bool{false, true}
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	var currentScore, finalScore tune.Score
	for _, isFinal := range order {
		candidate := current
		if isFinal {
			candidate = final
		}
		measured, err := deepMeasure(ctx, runner, candidate, profile, toolGate)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return DeepConfirmCheck{}, ctxErr
			}
			return DeepConfirmCheck{PredictedGainTokS: predictedGain, Error: err.Error()}, nil
		}
		if isFinal {
			finalScore = measured.Score
		} else {
			currentScore = measured.Score
		}
	}
	currentTokS := tune.ProfileTokS(currentScore, profile)
	finalTokS := tune.ProfileTokS(finalScore, profile)
	measuredGain := finalTokS - currentTokS
	return DeepConfirmCheck{Passed: true, CurrentTokS: currentTokS, FinalTokS: finalTokS, PredictedGainTokS: predictedGain, MeasuredGainTokS: measuredGain, PredictionErrorPercent: tune.PredictionErrorPercent(predictedGain, measuredGain)}, nil
}

func deepFitBaseline(ctx context.Context, runner *llamaTuneRunner, candidate tune.Candidate, profile tune.WorkloadProfile) (float64, error) {
	runs := make([]tune.Run, 0, 3)
	for i := 0; i < 3; i++ {
		run, err := runner.RunFitProfile(ctx, candidate, profile)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return 0, ctxErr
			}
			return 0, err
		}
		if ok, reason := tune.QualityCheck(run.Output); !ok {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return 0, ctxErr
			}
			return 0, errors.New(reason)
		}
		runs = append(runs, run)
	}
	score, err := tune.ScoreRuns(runs)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, ctxErr
		}
		return 0, err
	}
	return tune.ProfileTokS(score, profile), nil
}

func deepChangesOutput(current, candidate tune.Candidate) bool {
	return current.KV != candidate.KV || current.KVV != candidate.KVV || current.FlashAttn != candidate.FlashAttn
}

func bestDeepCandidateKeepingOutput(ranked []deepScoredCandidate, current tune.Candidate, profile tune.WorkloadProfile) (tune.Candidate, tune.Score) {
	best := deepScoredCandidate{candidate: current}
	bestValue := -1.0
	for _, item := range ranked {
		if item.candidate.KV != current.KV || item.candidate.KVV != current.KVV || item.candidate.FlashAttn != current.FlashAttn {
			continue
		}
		value := tune.ProfileTokS(item.score, profile)
		if value > bestValue {
			best, bestValue = item, value
		}
	}
	return best.candidate, best.score
}
