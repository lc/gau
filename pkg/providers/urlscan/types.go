package urlscan

import (
	"encoding/json"
	"strings"
)

type apiResponse struct {
	Status  int            `json:"status"`
	Results []searchResult `json:"results"`
	HasMore bool           `json:"has_more"`
}

type searchResult struct {
	Page archivedPage  `json:"page"`
	Sort []interface{} `json:"sort"`
}

type archivedPage struct {
	Domain   string `json:"domain"`
	MimeType string `json:"mimeType"`
	URL      string `json:"url"`
	Status   string `json:"status"`
}

func parseSort(sort []interface{}) string {
	var sortParam []string
	for _, t := range sort {
		switch v := t.(type) {
		case string:
			sortParam = append(sortParam, v)
		case json.Number:
			sortParam = append(sortParam, v.String())
		}
	}
	return strings.Join(sortParam, ",")
}
