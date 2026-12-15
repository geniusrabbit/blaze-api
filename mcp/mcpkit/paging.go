package mcpkit

import "encoding/json"

// PageInput is the common paging input of list tools; embed it in a tool's
// input struct.
type PageInput struct {
	Page     *int `json:"page,omitempty" jsonschema:"page number, starting at 1"`
	PageSize *int `json:"page_size,omitempty" jsonschema:"items per page"`
}

// Page is a resolved page: Number from 1, Size within bounds.
type Page struct {
	Number int
	Size   int
}

// Offset is the number of items before the page.
func (page Page) Offset() int { return (page.Number - 1) * page.Size }

// Resolve validates the input against defaultSize and maxSize.
func (input PageInput) Resolve(defaultSize, maxSize int) (Page, error) {
	page := Page{Number: 1, Size: defaultSize}
	if input.Page != nil {
		if *input.Page < 1 {
			return Page{}, InvalidArgument("page must be 1 or more.")
		}
		page.Number = *input.Page
	}
	if input.PageSize != nil {
		if *input.PageSize < 1 || *input.PageSize > maxSize {
			return Page{}, InvalidArgument("page_size must be between 1 and %d.", maxSize)
		}
		page.Size = *input.PageSize
	}
	return page, nil
}

// FitRows keeps as many leading rows as fit into budgetBytes of JSON, so a
// tool answer stays small enough for the model's context. It reports
// whether rows were cut; say so in the result ("truncated": true).
func FitRows[Row any](rows []Row, budgetBytes int) ([]Row, bool) {
	used := 2
	for index, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			return rows[:index], true
		}
		used += len(encoded) + 1
		if used > budgetBytes {
			return rows[:index], true
		}
	}
	return rows, false
}
