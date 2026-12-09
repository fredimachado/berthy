package setup

import (
	"encoding/json"
	"errors"

	"kedgr/internal/strictjson"
)

// HeldVolume is one requested name in the answer of `kedgr agent handoff-volumes`: whether the server's Docker holds a
// volume of that name, and its state.HandoffVolumeLabel when that is a valid move attempt ("" otherwise, and when not held).
type HeldVolume struct {
	Name    string `json:"name"`
	Held    bool   `json:"held"`
	Attempt string `json:"attempt"`
}

// heldVolumesLine is the one JSON line the helper prints. Pointers let the decoder refuse a missing or null member, as
// handoffStateLine does.
type heldVolumesLine struct {
	Volumes *[]heldVolumeEntry `json:"volumes"`
}

type heldVolumeEntry struct {
	Name    *string `json:"name"`
	Held    *bool   `json:"held"`
	Attempt *string `json:"attempt"`
}

// EncodeHeldVolumes is the helper's line for vs, ending in a newline.
func EncodeHeldVolumes(vs []HeldVolume) ([]byte, error) {
	entries := make([]heldVolumeEntry, 0, len(vs))
	for _, v := range vs {
		entries = append(entries, heldVolumeEntry{Name: ref(v.Name), Held: ref(v.Held), Attempt: ref(v.Attempt)})
	}
	b, err := json.Marshal(heldVolumesLine{Volumes: &entries})
	return append(b, '\n'), err
}

// errVolumesUnread is any answer of the volume helper that setup cannot read. It shows nothing of the answer.
var errVolumesUnread = errors.New("could not read the volumes")

// decodeHeldVolumes reads the helper's line for names: one object whose members are named exactly, each present and none
// null, with exactly one entry per requested name in the requested order, and an attempt that is "" or a move attempt, ""
// when not held. It returns each held name mapped to its attempt. Any other answer is errVolumesUnread (plan-471 A5).
func decodeHeldVolumes(line []byte, names []string) (map[string]string, error) {
	var l heldVolumesLine
	if strictjson.Unmarshal(line, &l) != nil || l.Volumes == nil || len(*l.Volumes) != len(names) {
		return nil, errVolumesUnread
	}
	held := map[string]string{}
	for i, e := range *l.Volumes {
		if e.Name == nil || e.Held == nil || e.Attempt == nil || *e.Name != names[i] ||
			*e.Attempt != "" && (!*e.Held || !ValidMoveAttempt(*e.Attempt)) {
			return nil, errVolumesUnread
		}
		if *e.Held {
			held[*e.Name] = *e.Attempt
		}
	}
	return held, nil
}
