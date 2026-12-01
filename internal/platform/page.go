package platform

import (
	"errors"
	"strconv"
)

type page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}

func pageLimit(input string, fallback int) (int, error) {
	if input == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(input)
	if err != nil || n < 1 || n > 100 {
		return 0, errors.New("limit must be between 1 and 100")
	}
	return n, nil
}
