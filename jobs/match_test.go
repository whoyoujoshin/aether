package jobs

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSkillsFor(t *testing.T) {
	require.Equal(t, []string{"fix", "node.js", "in", "c#"}, MatchWords("Fix Node.js... in C#!"))
	require.Equal(t, []string{"stanbul"}, MatchWords("İstanbul"), "only ASCII is lowercased; other letters separate")
	tags := []string{"Translation", "Machine Learning"}
	require.Equal(t, []string{"translation", "spanish", "machine learning"},
		SkillsFor("Translate a README into Spanish", tags, []string{"translation", "spanish", "machine learning", "learning machine", "go", "span"}))
	require.Equal(t, []string{"go/rust"}, SkillsFor("Port a go rust crate", nil, []string{"go/rust"}))
	require.Nil(t, SkillsFor("", nil, []string{"x"}))
	require.Equal(t, []string{"c++"}, SkillsFor("Review C++ code", nil, []string{"c++", "c"}), "c isn't a word of c++")
}
