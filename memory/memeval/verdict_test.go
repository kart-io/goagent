package memeval

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVerdictCorrect(t *testing.T) {
	for reply, want := range map[string]bool{
		"yes": true, "Yes.": true, "**Yes**": true, "答案：yes": true, "Yes, there is no conflict.": true,
		"There is no mismatch with the correct answer.\n\nYes": true,
		"The response does not add errors. Yes":                true,
		"no":                                                   false,
		"No.":                                                  false,
		"not yes":                                              false,
		"The answer is not \"yes\".":                           false,
		"It isn't yes":                                         false,
		"It isn’t **yes**":                                     false,
		"No, a yes would need the exact date.":                 false,
		"The user asked about yesterday. No":                   false,
		"The response only mentions yesterday.":                false,
		"":                                                     false,
	} {
		require.Equal(t, want, verdictCorrect(reply), "%q", reply)
	}
}
