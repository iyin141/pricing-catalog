package ecs

import (
	"encoding/json"
	"errors"
	"fmt"
)

// sourceEnvelope is one page of the Open Telekom Cloud Price Calculator API
// response. Only the fields the connector reads are declared.
type sourceEnvelope struct {
	Response struct {
		HTTPCode int         `json:"httpCode"`
		Code     string      `json:"code"`
		Message  string      `json:"message"`
		CachedAt string      `json:"cachedAt"`
		Stats    sourceStats `json:"stats"`
		// Result is keyed by service name. The ECS query returns one key,
		// "ecs". It decodes lazily so an unexpected shape fails clearly.
		Result json.RawMessage `json:"result"`
	} `json:"response"`
}

type sourceStats struct {
	Count          int `json:"count"`
	RecordsCount   int `json:"recordsCount"`
	MaxPages       int `json:"maxPages"`
	RecordsPerPage int `json:"recordsPerPage"`
	CurrentPage    int `json:"currentPage"`
}

// sourceItem is one price row. All price fields are strings such as
// "0,051175 EUR" or "1,434.000000 EUR"; see parseAmount.
type sourceItem struct {
	ID               string      `json:"id"`
	IDGroupTiered    string      `json:"idGroupTiered"`
	IDGroup          string      `json:"_idGroup"`
	ProductID        string      `json:"productId"`
	Flavor           string      `json:"opiFlavour"`
	ProductName      string      `json:"productName"`
	OSUnit           string      `json:"osUnit"`
	Currency         string      `json:"currency"`
	PriceAmount      string      `json:"priceAmount"`
	Unit             string      `json:"unit"`
	Description      string      `json:"description"`
	VCPU             string      `json:"vCpu"`
	RAM              string      `json:"ram"`
	AdditionalText   string      `json:"additionalText"`
	ServiceType      string      `json:"serviceType"`
	ProductParameter string      `json:"productIdParameter"`
	ProductSection   string      `json:"productSection"`
	ProductType      string      `json:"productType"`
	ProductFamily    string      `json:"productFamily"`
	ProductCategory  string      `json:"productCategory"`
	FromOn           json.Number `json:"fromOn"`
	UpTo             json.Number `json:"upTo"`
	Region           string      `json:"region"`
	IsMRC            bool        `json:"isMRC"`
	R12              string      `json:"R12"`
	R24              string      `json:"R24"`
	R36              string      `json:"R36"`
	RU12             string      `json:"RU12"`
	RU24             string      `json:"RU24"`
	RU36             string      `json:"RU36"`
}

var errNoServiceResult = errors.New("response has no ecs result")

// decodePage decodes one API page and returns its stats and ECS rows.
func decodePage(data []byte) (sourceStats, []sourceItem, error) {
	var env sourceEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return sourceStats{}, nil, fmt.Errorf("decode response: %w", err)
	}

	if env.Response.HTTPCode != 0 && env.Response.HTTPCode != 200 {
		return sourceStats{}, nil, fmt.Errorf("api reported httpCode %d: %s", env.Response.HTTPCode, env.Response.Message)
	}

	// An empty or missing result means the API answered without data. For
	// a filter with no matches it sends an empty array, which also has no
	// "ecs" key. Either way there is nothing to normalize.
	var result map[string][]sourceItem
	if len(env.Response.Result) > 0 && string(env.Response.Result) != "[]" {
		if err := json.Unmarshal(env.Response.Result, &result); err != nil {
			return sourceStats{}, nil, fmt.Errorf("decode result: %w", err)
		}
	}

	items, ok := result[serviceName]
	if !ok {
		return env.Response.Stats, nil, errNoServiceResult
	}
	return env.Response.Stats, items, nil
}
