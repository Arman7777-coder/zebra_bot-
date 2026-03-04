package maps

import (
	"context"
	"math"
)

type Client interface {
	Geocode(ctx context.Context, query string) ([]Place, error)
	SearchPOI(ctx context.Context, placeType, proximity string, limit int) ([]Place, error)
	ReverseGeocode(ctx context.Context, lat, lng float64) (string, error)
}

// Haversine distance in kilometers.
func DistanceKM(lat1, lng1, lat2, lng2 float64) float64 {
	const R = 6371.0
	dLat := (lat2 - lat1) * (3.141592653589793 / 180)
	dLng := (lng2 - lng1) * (3.141592653589793 / 180)
	a := sin2(dLat/2) + math.Cos(lat1*(math.Pi/180))*math.Cos(lat2*(math.Pi/180))*sin2(dLng/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return R * c
}

func sin2(x float64) float64 { return math.Sin(x) * math.Sin(x) }
