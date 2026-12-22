package utils

import (
	"log"
	"math"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
)

func NormalizeVectors(tracks map[string]models.AudioTrack, featureDimensions int) map[string][]float64 {
	start := time.Now()

	if len(tracks) == 0 {
		return map[string][]float64{}
	}

	means := make([]float64, featureDimensions)
	stddev := make([]float64, featureDimensions)

	for _, track := range tracks {
		if len(track.Vector) != featureDimensions {
			continue
		}

		for i, value := range track.Vector {
			means[i] += value
		}
	}

	count := float64(len(tracks))

	for i := range means {
		means[i] /= count
	}

	for _, track := range tracks {
		if len(track.Vector) != featureDimensions {
			continue
		}

		for i, value := range track.Vector {
			difference := value - means[i]
			stddev[i] += difference * difference
		}
	}

	for i := range stddev {
		stddev[i] = math.Sqrt(stddev[i] / count)

		if stddev[i] < 1e-9 {
			stddev[i] = 1
		}
	}

	result := make(map[string][]float64, len(tracks))

	for id, track := range tracks {
		if len(track.Vector) != featureDimensions {
			log.Printf(
				"recommendations: skipping vector with invalid dimensions: id=%s dimensions=%d",
				id,
				len(track.Vector),
			)
			continue
		}

		vector := make([]float64, featureDimensions)

		for i, value := range track.Vector {
			vector[i] = (value - means[i]) / stddev[i]
		}

		result[id] = vector
	}

	log.Printf(
		"recommendations: vectors normalized: tracks=%d dimensions=%d duration=%s",
		len(result),
		featureDimensions,
		time.Since(start),
	)

	return result
}

func SquaredDistance(a, b []float64) float64 {
	if len(a) != len(b) {
		return math.MaxFloat64
	}

	var result float64

	for i := range a {
		difference := a[i] - b[i]
		result += difference * difference
	}

	return result
}

func CalculateClastersCount(idsCount, maxClusters int) int {
	k := int(math.Sqrt(float64(idsCount) / 2))

	if k < 2 {
		k = 2
	}
	if k > maxClusters {
		k = maxClusters
	}
	if k > idsCount {
		k = idsCount
	}

	return k
}
