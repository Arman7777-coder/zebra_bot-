package maps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type MapboxClient struct {
	accessToken string
	client      *http.Client
}

func NewMapboxClient(accessToken string, timeout time.Duration) (*MapboxClient, error) {
	if strings.TrimSpace(accessToken) == "" {
		return nil, errors.New("mapbox access token is required")
	}
	return &MapboxClient{
		accessToken: accessToken,
		client:      &http.Client{Timeout: timeout},
	}, nil
}

func (m *MapboxClient) Geocode(ctx context.Context, query string) ([]Place, error) {
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("empty query")
	}
	return m.search(ctx, query, "", 5, "")
}

func (m *MapboxClient) SearchPOI(ctx context.Context, placeType, proximity string, limit int) ([]Place, error) {
	category := mapboxCategory(placeType)
	return m.search(ctx, placeType, proximity, limit, category)
}

func (m *MapboxClient) ReverseGeocode(ctx context.Context, lat, lng float64) (string, error) {
	endpoint := fmt.Sprintf("https://api.mapbox.com/geocoding/v5/mapbox.places/%f,%f.json", lng, lat)
	params := url.Values{}
	params.Set("access_token", m.accessToken)
	params.Set("limit", "1")
	params.Set("language", "hy,en,ru")
	if VerboseEnabled() {
		log.Printf("maps: mapbox reverse request latlng=%f,%f", lat, lng)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return "", err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("mapbox reverse error: %s", resp.Status)
	}

	var parsed struct {
		Features []struct {
			PlaceName string `json:"place_name"`
		} `json:"features"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if len(parsed.Features) == 0 {
		return "", errors.New("not found")
	}
	return parsed.Features[0].PlaceName, nil
}

func (m *MapboxClient) search(ctx context.Context, query, proximity string, limit int, category string) ([]Place, error) {
	if limit <= 0 {
		limit = 20
	}
	endpoint := fmt.Sprintf("https://api.mapbox.com/geocoding/v5/mapbox.places/%s.json", url.PathEscape(query))
	params := url.Values{}
	params.Set("access_token", m.accessToken)
	params.Set("limit", fmt.Sprintf("%d", limit))
	params.Set("language", "hy,en,ru")
	types := "poi,address,place,locality,neighborhood"
	params.Set("types", types)
	if proximity != "" {
		params.Set("proximity", proximity)
	}
	if category != "" {
		params.Set("categories", category)
	}
	if VerboseEnabled() {
		log.Printf("maps: mapbox search request query=%q proximity=%q category=%q limit=%d", query, proximity, category, limit)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mapbox search error: %s", resp.Status)
	}

	var parsed struct {
		Features []struct {
			Text      string    `json:"text"`
			PlaceName string    `json:"place_name"`
			Center    []float64 `json:"center"`
		} `json:"features"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}

	places := make([]Place, 0, len(parsed.Features))
	for _, f := range parsed.Features {
		if len(f.Center) != 2 {
			continue
		}
		places = append(places, Place{
			Name:      f.Text,
			Address:   f.PlaceName,
			Latitude:  f.Center[1],
			Longitude: f.Center[0],
		})
	}
	log.Printf("maps: mapbox search query=%q proximity=%q category=%q results=%d", query, proximity, category, len(places))
	if VerboseEnabled() {
		for i, place := range places {
			if i >= 10 {
				break
			}
			log.Printf("maps: mapbox search[%d] name=%q address=%q lat=%f lng=%f", i+1, place.Name, place.Address, place.Latitude, place.Longitude)
		}
	}
	return places, nil
}

func mapboxCategory(placeType string) string {
	switch strings.ToLower(strings.TrimSpace(placeType)) {
	case "pharmacy":
		return "pharmacy"
	case "hospital":
		return "hospital"
	case "gas station":
		return "gas station"
	case "supermarket":
		return "grocery"
	case "bank":
		return "bank"
	case "school":
		return "school"
	case "airport":
		return "airport"
	case "cafe":
		return "cafe,coffee shop"
	case "restaurant":
		return "restaurant"
	case "bar":
		return "bar"
	case "circus":
		return "circus"
	case "cascade complex":
		return "tourist attraction"
	default:
		return ""
	}
}
