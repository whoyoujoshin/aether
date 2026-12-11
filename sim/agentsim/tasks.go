package main

import (
	"fmt"
	"math/rand"
	"strings"
)

// A job on the simulated board is a task anyone can check from its spec
// alone: write a list of words in reverse order. The poster, an arbiter,
// the simulator's own monitor and a model agent all check a delivery the
// same way, so whether it was right is a fact, not an opinion.

var taskWords = []string{
	"amber", "basalt", "cobalt", "dune", "ember", "fjord", "garnet", "harbor",
	"indigo", "jasper", "kelp", "lagoon", "marble", "nectar", "onyx", "pebble",
	"quartz", "russet", "saffron", "tundra", "umber", "velvet", "willow", "xenon",
	"yarrow", "zephyr", "acorn", "bramble", "cinder", "delta", "estuary", "flint",
	"glacier", "heather", "iris", "juniper", "kestrel", "lichen", "meadow", "nimbus",
	"orchid", "prairie", "quill", "ripple", "sorrel", "thistle", "upland", "vale",
}

const taskWordsPrefix = "WORDS:"

type task struct {
	Title       string
	Description string
	Words       []string
}

// newTask makes a task of n words; tag makes its title unique.
func newTask(r *rand.Rand, n int, tag string) task {
	words := make([]string, n)
	for i := range words {
		words[i] = taskWords[r.Intn(len(taskWords))]
	}
	return task{
		Title: fmt.Sprintf("Reverse %d words (%s)", n, tag),
		Description: "Write the words on the WORDS line in reverse order, separated by single spaces, and nothing else.\n" +
			taskWordsPrefix + " " + strings.Join(words, " ") + "\n" +
			"The delivery is checked word for word against the WORDS line.",
		Words: words,
	}
}

// taskFromSpec reads the words back out of a job's description; ok is
// false for a job that isn't one of these tasks.
func taskFromSpec(description string) (words []string, ok bool) {
	for _, line := range strings.Split(description, "\n") {
		line = strings.TrimSpace(line)
		if rest, found := strings.CutPrefix(line, taskWordsPrefix); found {
			words = strings.Fields(rest)
			return words, len(words) > 0
		}
	}
	return nil, false
}

// answer is the correct delivery.
func answer(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[len(words)-1-i] = w
	}
	return strings.Join(out, " ")
}

// wrongAnswer is what a cheating seller delivers: the words as given,
// which looks like work and isn't (a list that reads the same either way
// gets a word dropped, so it is still wrong).
func wrongAnswer(words []string) string {
	out := strings.Join(words, " ")
	if out == answer(words) {
		return strings.Join(words[:len(words)-1], " ")
	}
	return out
}

// checkDelivery says whether delivered is the right answer, ignoring case,
// surrounding space and runs of whitespace.
func checkDelivery(words []string, delivered string) bool {
	return strings.Join(strings.Fields(strings.ToLower(delivered)), " ") == strings.ToLower(answer(words))
}
