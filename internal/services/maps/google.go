package maps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type GoogleClient struct {
	apiKey string
	radius int
	lat    float64
	lng    float64
	client *http.Client
}

func NewGoogleClient(apiKey string, radius int, lat, lng float64, timeout time.Duration) (*GoogleClient, error) {
	if apiKey == "" {
		return nil, errors.New("google maps API key is required")
	}
	if radius <= 0 {
		radius = 2000
	}
	return &GoogleClient{
		apiKey: apiKey,
		radius: radius,
		lat:    lat,
		lng:    lng,
		client: &http.Client{Timeout: timeout},
	}, nil
}

func (g *GoogleClient) SearchPOI(ctx context.Context, placeType, proximity string, limit int) ([]Place, error) {
	if placeType == "" {
		return nil, errors.New("empty place type")
	}
	start := time.Now()
	if limit <= 0 {
		limit = 20
	}
	lat, lng := g.lat, g.lng
	if proximity != "" {
		if pLat, pLng, ok := parseLatLng(proximity); ok {
			lat, lng = pLat, pLng
		}
	}

	endpoint := "https://maps.googleapis.com/maps/api/place/textsearch/json"
	params := url.Values{}
	params.Set("query", placeType)
	params.Set("location", fmt.Sprintf("%f,%f", lat, lng))
	params.Set("radius", strconv.Itoa(g.radius))
	params.Set("key", g.apiKey)
	if googleType := googlePlaceType(placeType); googleType != "" {
		params.Set("type", googleType)
	}
	if VerboseEnabled() {
		log.Printf("maps: google search_poi request query=%q location=%f,%f radius=%d type=%q", placeType, lat, lng, g.radius, params.Get("type"))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  string `json:"status"`
		Results []struct {
			Name     string `json:"name"`
			Address  string `json:"formatted_address"`
			Geometry struct {
				Location struct {
					Lat float64 `json:"lat"`
					Lng float64 `json:"lng"`
				} `json:"location"`
			} `json:"geometry"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		log.Printf("maps: search_poi decode failed query=%q proximity=%q err=%v duration=%s", placeType, proximity, err, time.Since(start))
		return nil, err
	}
	if parsed.Status != "OK" && parsed.Status != "ZERO_RESULTS" {
		log.Printf("maps: search_poi query=%q proximity=%q status=%s duration=%s", placeType, proximity, parsed.Status, time.Since(start))
		return nil, fmt.Errorf("google places error: %s", parsed.Status)
	}
	results := make([]Place, 0, len(parsed.Results))
	first := ""
	for _, result := range parsed.Results {
		if len(results) >= limit {
			break
		}
		if first == "" {
			first = fmt.Sprintf("%s | %s", result.Name, result.Address)
		}
		results = append(results, Place{
			Name:      result.Name,
			Address:   result.Address,
			Latitude:  result.Geometry.Location.Lat,
			Longitude: result.Geometry.Location.Lng,
		})
	}
	log.Printf("maps: search_poi query=%q proximity=%q status=%s results=%d duration=%s first=%q", placeType, proximity, parsed.Status, len(results), time.Since(start), first)
	if VerboseEnabled() {
		for i, place := range results {
			if i >= 10 {
				break
			}
			log.Printf("maps: google search_poi[%d] name=%q address=%q lat=%f lng=%f", i+1, place.Name, place.Address, place.Latitude, place.Longitude)
		}
	}
	return results, nil
}

func (g *GoogleClient) Geocode(ctx context.Context, query string) ([]Place, error) {
	if query == "" {
		return nil, errors.New("empty query")
	}
	start := time.Now()
	endpoint := "https://maps.googleapis.com/maps/api/geocode/json"
	params := url.Values{}
	params.Set("address", query)
	params.Set("key", g.apiKey)
	params.Set("components", "country:AM")
	params.Set("region", "AM")
	if VerboseEnabled() {
		log.Printf("maps: google geocode request address=%q components=%q region=%q", query, params.Get("components"), params.Get("region"))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  string `json:"status"`
		Results []struct {
			FormattedAddress string `json:"formatted_address"`
			Geometry         struct {
				Location struct {
					Lat float64 `json:"lat"`
					Lng float64 `json:"lng"`
				} `json:"location"`
			} `json:"geometry"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		log.Printf("maps: geocode decode failed query=%q err=%v duration=%s", query, err, time.Since(start))
		return nil, err
	}
	if parsed.Status != "OK" && parsed.Status != "ZERO_RESULTS" {
		log.Printf("maps: geocode query=%q status=%s duration=%s", query, parsed.Status, time.Since(start))
		return nil, fmt.Errorf("google geocode error: %s", parsed.Status)
	}
	first := ""
	if len(parsed.Results) == 0 {
		proximity := fmt.Sprintf("%f,%f", g.lng, g.lat)
		places, err := g.SearchPOI(ctx, query, proximity, 20)
		if err != nil {
			return nil, err
		}
		log.Printf("maps: geocode query=%q status=%s results=%d duration=%s first=%q (fallback poi)", query, parsed.Status, len(places), time.Since(start), first)
		return places, nil
	}

	results := make([]Place, 0, len(parsed.Results))
	for _, result := range parsed.Results {
		if first == "" {
			first = result.FormattedAddress
		}
		results = append(results, Place{
			Name:      result.FormattedAddress,
			Address:   result.FormattedAddress,
			Latitude:  result.Geometry.Location.Lat,
			Longitude: result.Geometry.Location.Lng,
		})
	}
	log.Printf("maps: geocode query=%q status=%s results=%d duration=%s first=%q", query, parsed.Status, len(results), time.Since(start), first)
	if VerboseEnabled() {
		for i, place := range results {
			if i >= 10 {
				break
			}
			log.Printf("maps: google geocode[%d] address=%q lat=%f lng=%f", i+1, place.Address, place.Latitude, place.Longitude)
		}
	}
	return results, nil
}

func (g *GoogleClient) ReverseGeocode(ctx context.Context, lat, lng float64) (string, error) {
	start := time.Now()
	endpoint := "https://maps.googleapis.com/maps/api/geocode/json"
	params := url.Values{}
	params.Set("latlng", fmt.Sprintf("%f,%f", lat, lng))
	params.Set("key", g.apiKey)
	if VerboseEnabled() {
		log.Printf("maps: google reverse request latlng=%f,%f", lat, lng)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return "", err
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  string `json:"status"`
		Results []struct {
			FormattedAddress string `json:"formatted_address"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		log.Printf("maps: reverse decode failed lat=%f lng=%f err=%v duration=%s", lat, lng, err, time.Since(start))
		return "", err
	}
	if parsed.Status != "OK" && parsed.Status != "ZERO_RESULTS" {
		log.Printf("maps: reverse lat=%f lng=%f status=%s duration=%s", lat, lng, parsed.Status, time.Since(start))
		return "", fmt.Errorf("google reverse geocode error: %s", parsed.Status)
	}
	first := ""
	if len(parsed.Results) > 0 {
		first = parsed.Results[0].FormattedAddress
	}
	log.Printf("maps: reverse lat=%f lng=%f status=%s results=%d duration=%s first=%q", lat, lng, parsed.Status, len(parsed.Results), time.Since(start), first)
	if len(parsed.Results) == 0 {
		return "", nil
	}
	return parsed.Results[0].FormattedAddress, nil
}

func parseLatLng(value string) (float64, float64, bool) {
	parts := strings.Split(strings.TrimSpace(value), ",")
	if len(parts) != 2 {
		return 0, 0, false
	}
	lng, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	lat, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return lat, lng, true
}

func googlePlaceType(placeType string) string {
	normalized := strings.ToLower(strings.TrimSpace(placeType))
	if strings.Contains(normalized, "supermarket") {
		return "supermarket"
	}
	switch normalized {
	case "pharmacy":
		return "pharmacy"
	case "hospital":
		return "hospital"
	case "gas station":
		return "gas_station"
	case "supermarket":
		return "supermarket"
	case "bank":
		return "bank"
	case "school":
		return "school"
	case "airport":
		return "airport"
	case "cafe":
		return "cafe"
	case "restaurant":
		return "restaurant"
	case "bar":
		return "bar"
	case "tourist_attraction":
		return "tourist_attraction"
	default:
		return ""
	}
}
