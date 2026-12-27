package common

// VoteUp is the only vote there is; no vote is null.
const VoteUp = "up"

// VoteValue is the API value of a helpful vote.
func VoteValue(voted bool) *string {
	if !voted {
		return nil
	}
	up := VoteUp
	return &up
}

// VoteResult is the answer to a helpful vote.
type VoteResult struct {
	HelpfulCount int32   `json:"helpfulCount"`
	MyVote       *string `json:"myVote"`
}

// VoteRequest accepts both names of the direction: "direction" and "dir".
type VoteRequest struct {
	Direction string `json:"direction"`
	Dir       string `json:"dir"`
}

// Up reports whether the vote is set (up) or removed (clear). field is the name
// reported for any other value.
func (v VoteRequest) Up(field string) (bool, error) {
	value := v.Direction
	if value == "" {
		value = v.Dir
	}
	switch value {
	case VoteUp:
		return true, nil
	case "clear":
		return false, nil
	}
	return false, ErrValidation(field, field+` must be "up" or "clear"`)
}
