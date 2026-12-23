package services

import (
	"encoding/json"
	"log"
	"math"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/netrabbit-off/rabbit-hole/pkg/models"
	"github.com/netrabbit-off/rabbit-hole/pkg/utils"
)

const (
	LibraryFile  = "library.json"
	FeaturesFile = "audio_features.json"
	StateFile    = "recommender_state.json"

	BatchSize   = 50
	MaxClusters = 12
)

const featureDimensions = 51

type Recommender struct {
	Tracks   map[string]models.AudioTrack
	Vectors  map[string][]float64
	Clusters map[int][]string
	Scaled   map[string][]float64
}

// ------------------------------------------------------------
// CLUSTERING
// ------------------------------------------------------------

// vectors = { "id": [51 vectors], ... }
// out = { "1": [track, ...], ... }
func clusterTracks(vectors map[string][]float64) map[int][]string {
	start := time.Now()

	ids := make([]string, 0, len(vectors))
	for id, vector := range vectors {
		if len(vector) != featureDimensions {
			log.Printf(
				"recommendations: skipping vector during clustering: id=%s dimensions=%d",
				id,
				len(vector),
			)
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)

	if len(ids) == 0 {
		log.Printf("recommendations: clustering skipped: no vectors")
		return map[int][]string{}
	}
	if len(ids) == 1 {
		log.Printf("recommendations: clustering skipped: only one track")

		return map[int][]string{
			0: ids,
		}
	}

	k := utils.CalculateClastersCount(len(ids), MaxClusters)
	log.Printf(
		"recommendations: clustering started: tracks=%d clusters=%d",
		len(ids),
		k,
	)

	rng := rand.New(rand.NewSource(42))

	centroids := make([][]float64, k)

	// ----- K-means++ initialization -----

	// random track is first centroid
	centroids[0] = append(
		[]float64(nil),
		vectors[ids[rng.Intn(len(ids))]]...,
	)

	// init centroids
	for c := 1; c < k; c++ {
		// находим минимальные расстояния от центроидов до треков
		distances := make([]float64, len(ids))
		var total float64
		for i, id := range ids {
			minimum := math.MaxFloat64
			for j := 0; j < c; j++ {
				distance := utils.SquaredDistance(
					vectors[id],
					centroids[j],
				)
				if distance < minimum {
					minimum = distance
				}
			}
			distances[i] = minimum
			total += minimum
		}
		if total == 0 {
			centroids[c] = append(
				[]float64(nil),
				vectors[ids[c]]...,
			)
			continue
		}

		// генерируем случайный радиус в котором будем искать новый центроид
		target := rng.Float64() * total
		// ищем трек ближайший к границе радиуса и назначаем его новым центроидом
		var accumulated float64 // аккумулятор
		chosen := 0
		// проходим дистанции и накапливаем
		for i, distance := range distances {
			accumulated += distance

			// как только аккумулятор превосходит радиус - текущий трек назначается новым центроидом
			if accumulated >= target {
				chosen = i
				break
			}
		}
		centroids[c] = append(
			[]float64(nil),
			vectors[ids[chosen]]...,
		)
	}

	// -1 гарантирует, что первая итерация назначит все треки.
	// Ведь изначально массив забит нулями, а значит все треки относятся 0 кластеру
	assignments := make([]int, len(ids))
	for i := range assignments {
		assignments[i] = -1
	}

	iterations := 0
	for iteration := 0; iteration < 30; iteration++ {
		iterations++

		// перебираем все треки и находим им самый подходящий кластер
		changed := false
		for i, id := range ids {
			bestCluster := 0
			bestDistance := math.MaxFloat64

			// назначаем каждому треку ближайший кластер
			for c := 0; c < k; c++ {
				distance := utils.SquaredDistance(
					vectors[id],
					centroids[c],
				)
				if distance < bestDistance {
					bestDistance = distance
					bestCluster = c
				}
			}

			// если кластер поменялся с последней итерации - по новой, Миша, все хуйня
			if assignments[i] != bestCluster {
				assignments[i] = bestCluster
				changed = true
			}
		}

		counts := make([]int, k)
		sums := make([][]float64, k)
		for c := range sums { // заполняем нулями, чтобы компилятор не дал черенком от лопаты по хребтине
			sums[c] = make([]float64, featureDimensions)
		}

		// перебираем треки и считаем сумму векторов и кол-во треков
		for i, id := range ids {
			cluster := assignments[i]
			counts[cluster]++
			for d, value := range vectors[id] {
				sums[cluster][d] += value
			}
		}

		// находим новые центроиды
		for c := 0; c < k; c++ {
			if counts[c] == 0 {
				continue
			}
			for d := range sums[c] {
				centroids[c][d] = sums[c][d] / float64(counts[c]) // new centroid
			}
		}

		// if clusters is stabled => exit
		if !changed {
			break
		}
	}

	result := make(map[int][]string)

	// сейчас есть map[track]cluster - а нам нужно map[cluster][]track
	// перебираем треки
	for i, id := range ids {
		// кластером назначается кластер текущего трека
		cluster := assignments[i]
		// к кластеру добавляем трек
		result[cluster] = append(result[cluster], id)
	}

	type group struct {
		ids []string
	}
	// упаковываем кластеры в группы для удобства сортировки + отбрасываем пустые кластеры
	groups := make([]group, 0, len(result))
	for _, clusterIDs := range result {
		if len(clusterIDs) > 0 {
			groups = append(groups, group{
				ids: clusterIDs,
			})
		}
	}

	// сортируем кластеры по количеству треков в них
	sort.Slice(groups, func(i, j int) bool {
		if len(groups[i].ids) == len(groups[j].ids) {
			return groups[i].ids[0] < groups[j].ids[0]
		}
		return len(groups[i].ids) > len(groups[j].ids)
	})

	// упаковывем группы в перенумерованную мапу
	renumbered := make(map[int][]string)
	for i, group := range groups {
		renumbered[i] = group.ids
	}

	log.Printf(
		"recommendations: clustering completed: tracks=%d clusters=%d iterations=%d duration=%s",
		len(ids),
		len(renumbered),
		iterations,
		time.Since(start),
	)

	for clusterID, clusterIDs := range renumbered {
		log.Printf(
			"recommendations: cluster=%d tracks=%d",
			clusterID+1,
			len(clusterIDs),
		)
	}

	return renumbered
}

// ------------------------------------------------------------
// RECOMMENDER INITIALIZATION
// ------------------------------------------------------------

func NewRecommender() (*Recommender, error) {
	start := time.Now()

	log.Printf("recommendations: initialization started")

	tracks, err := utils.LoadAudioTracks(LibraryFile, FeaturesFile, featureDimensions)
	if err != nil {
		log.Printf(
			"recommendations: initialization failed during loading: %v",
			err,
		)

		return nil, err
	}

	scaled := utils.NormalizeVectors(tracks, featureDimensions)

	clusters := clusterTracks(scaled)

	recommender := &Recommender{
		Tracks:   tracks,
		Vectors:  scaled,
		Clusters: clusters,
		Scaled:   scaled,
	}

	log.Printf(
		"recommendations: initialized: tracks=%d vectors=%d clusters=%d duration=%s",
		len(tracks),
		len(scaled),
		len(clusters),
		time.Since(start),
	)

	return recommender, nil
}

// ------------------------------------------------------------
// TRACK HELPERS
// ------------------------------------------------------------

func (r *Recommender) trackIDs() []string {
	result := make([]string, 0, len(r.Tracks))

	for id := range r.Tracks {
		result = append(result, id)
	}

	sort.Strings(result)

	return result
}

// ------------------------------------------------------------
// CLUSTER RANKING
// ------------------------------------------------------------

func (r *Recommender) rankedCluster(
	ids []string,
	feedback map[string]string,
	playback map[string][]models.PlaybackRecord,
) []string {
	start := time.Now()

	result := make([]string, 0, len(ids))

	disliked := 0

	for _, id := range ids {
		// отбрасываем непонравившееся треки
		if feedback[id] == "dislike" {
			disliked++
			continue
		}

		result = append(result, id)
	}

	score := func(id string) float64 {
		value := 0.0

		if feedback[id] == "like" {
			value += 100
		}

		// начисляем очки за прослушивание
		for _, event := range playback[id] {
			if event.Event != "play" && event.Event != "ended" {
				continue
			}

			age := time.Since(event.At).Hours() / 24

			if age < 0 {
				age = 0
			}

			value += 1 + 4*math.Exp(-age/30)
		}

		return value
	}

	// сортируем по убиванию очков
	sort.SliceStable(result, func(i, j int) bool {
		left := score(result[i])
		right := score(result[j])

		if left == right {
			return result[i] < result[j]
		}

		return left > right
	})

	log.Printf(
		"recommendations: cluster ranked: input=%d output=%d disliked=%d duration=%s",
		len(ids),
		len(result),
		disliked,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// REPLAY MIX
// ------------------------------------------------------------

func (r *Recommender) replayMix(
	feedback map[string]string,
	playback map[string][]models.PlaybackRecord,
) []string {
	start := time.Now()

	type scored struct {
		id    string
		score float64
	}

	items := make([]scored, 0)

	disliked := 0
	unplayed := 0

	for id := range r.Tracks {
		// отбрасываем непонравившееся треки
		if feedback[id] == "dislike" {
			disliked++
			continue
		}

		score := 0.0

		// начисляем очки за прослушивание
		for _, event := range playback[id] {
			if event.Event != "play" && event.Event != "ended" {
				continue
			}

			age := time.Since(event.At).Hours() / 24

			if age < 0 {
				age = 0
			}

			if age <= 30 {
				score += 1 + 4*math.Exp(-age/30)
			} else {
				score += 0.15
			}
		}

		// начисляем очки за лайк
		if feedback[id] == "like" {
			score += 0.5
		}

		if score > 0 {
			items = append(items, scored{
				id:    id,
				score: score,
			})
		} else {
			unplayed++
		}
	}

	// сортируем по убыванию очков
	sort.Slice(items, func(i, j int) bool {
		if items[i].score == items[j].score {
			return items[i].id < items[j].id
		}

		return items[i].score > items[j].score
	})

	result := make([]string, 0, len(items))

	for _, item := range items {
		result = append(result, item.id)
	}

	log.Printf(
		"recommendations: replay mix generated: tracks=%d output=%d disliked=%d without_score=%d duration=%s",
		len(r.Tracks),
		len(result),
		disliked,
		unplayed,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// DISCOVER MIX
// ------------------------------------------------------------

func (r *Recommender) discoverMix(
	feedback map[string]string,
	playback map[string][]models.PlaybackRecord,
) []string {
	start := time.Now()

	var profile []float64
	count := 0

	// составляем музыкальный профиль
	for id, value := range feedback {
		// отбрасываем непонравившиеся треки
		if value != "like" {
			continue
		}

		vector, exists := r.Vectors[id]

		if !exists {
			continue
		}

		if len(vector) != featureDimensions {
			continue
		}

		if profile == nil {
			profile = make([]float64, len(vector))
		}

		for i := range vector {
			profile[i] += vector[i]
		}

		count++
	}

	if count == 0 {
		log.Printf(
			"recommendations: discover mix skipped: no valid liked tracks",
		)

		return nil
	}

	for i := range profile {
		profile[i] /= float64(count)
	}

	type candidate struct {
		id       string
		distance float64
	}

	items := make([]candidate, 0)

	disliked := 0
	liked := 0
	played := 0

	for id, vector := range r.Vectors {
		if len(vector) != featureDimensions {
			continue
		}

		if feedback[id] == "dislike" {
			disliked++
			continue
		}

		if feedback[id] == "like" {
			liked++
			continue
		}

		// Discover ориентирован на ещё не прослушанные треки.
		if len(playback[id]) > 0 {
			played++
			continue
		}

		distance := utils.SquaredDistance(profile, vector)

		items = append(items, candidate{
			id:       id,
			distance: distance,
		})
	}

	// сортируем по соответствию вкусов
	sort.Slice(items, func(i, j int) bool {
		if items[i].distance == items[j].distance {
			return items[i].id < items[j].id
		}

		return items[i].distance < items[j].distance
	})

	result := make([]string, 0, len(items))

	for _, item := range items {
		result = append(result, item.id)
	}

	log.Printf(
		"recommendations: discover mix generated: liked_profile=%d candidates=%d excluded_liked=%d excluded_disliked=%d excluded_played=%d duration=%s",
		count,
		len(result),
		liked,
		disliked,
		played,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// SIMILAR TRACKS
// ------------------------------------------------------------

// similarTracks возвращает ID треков, похожих на trackID,
// отсортированных по акустической близости (евклидово расстояние
// по нормализованным векторам). Исключает сам трек и дизлайкнутые.
// Прослушанные НЕ исключаются.
func (r *Recommender) SimilarTracks(
	trackID string,
	feedback map[string]string,
	playback map[string][]models.PlaybackRecord,
) []string {
	start := time.Now()

	target, exists := r.Vectors[trackID]
	if !exists || len(target) != featureDimensions {
		log.Printf(
			"recommendations: similar skipped: track=%s reason=no_vector",
			trackID,
		)
		return nil
	}

	type candidate struct {
		id       string
		distance float64
	}

	items := make([]candidate, 0)

	excludedSelf := 0
	excludedDisliked := 0

	for id, vector := range r.Vectors {
		if len(vector) != featureDimensions {
			continue
		}

		if id == trackID {
			excludedSelf++
			continue
		}

		if feedback[id] == "dislike" {
			excludedDisliked++
			continue
		}

		distance := utils.SquaredDistance(target, vector)

		items = append(items, candidate{
			id:       id,
			distance: distance,
		})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].distance == items[j].distance {
			return items[i].id < items[j].id
		}
		return items[i].distance < items[j].distance
	})

	const limit = 30

	result := make([]string, 0, limit)
	for _, item := range items {
		result = append(result, item.id)
		if len(result) >= limit {
			break
		}
	}

	log.Printf(
		"recommendations: similar generated: track=%s candidates=%d output=%d excluded_self=%d excluded_disliked=%d duration=%s",
		trackID,
		len(items),
		len(result),
		excludedSelf,
		excludedDisliked,
		time.Since(start),
	)

	return result
}

// ------------------------------------------------------------
// STATE
// ------------------------------------------------------------

func LoadRecommendationState() models.RecommendationState {
	start := time.Now()

	state := models.RecommendationState{
		Feedback: make(map[string]string),
		Playback: make(map[string][]models.PlaybackRecord),
		Sessions: make(map[string][]string),
		Offsets:  make(map[string]int),
	}

	data, err := os.ReadFile(StateFile)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf(
				"recommendations: failed to read state file: %v",
				err,
			)
		} else {
			log.Printf(
				"recommendations: state file not found, using empty state",
			)
		}

		return state
	}

	if err := json.Unmarshal(data, &state); err != nil {
		log.Printf(
			"recommendations: invalid state file, using empty state: %v",
			err,
		)

		state = models.RecommendationState{
			Feedback: make(map[string]string),
			Playback: make(map[string][]models.PlaybackRecord),
			Sessions: make(map[string][]string),
			Offsets:  make(map[string]int),
		}

		return state
	}

	if state.Feedback == nil {
		state.Feedback = make(map[string]string)
	}

	if state.Playback == nil {
		state.Playback = make(map[string][]models.PlaybackRecord)
	}

	if state.Sessions == nil {
		state.Sessions = make(map[string][]string)
	}

	if state.Offsets == nil {
		state.Offsets = make(map[string]int)
	}

	log.Printf(
		"recommendations: state loaded: feedback=%d playback_tracks=%d sessions=%d duration=%s",
		len(state.Feedback),
		len(state.Playback),
		len(state.Sessions),
		time.Since(start),
	)

	return state
}

func SaveRecommendationState(state models.RecommendationState) error {
	start := time.Now()

	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		log.Printf(
			"recommendations: failed to encode state: %v",
			err,
		)

		return err
	}

	temp := StateFile + ".tmp"

	if err := os.WriteFile(temp, data, 0o600); err != nil {
		log.Printf(
			"recommendations: failed to write temporary state: %v",
			err,
		)

		return err
	}

	if err := os.Rename(temp, StateFile); err != nil {
		log.Printf(
			"recommendations: failed to replace state file: %v",
			err,
		)

		return err
	}

	log.Printf(
		"recommendations: state saved: size=%d duration=%s",
		len(data),
		time.Since(start),
	)

	return nil
}

// ------------------------------------------------------------
// PLAYLIST IDS
// ------------------------------------------------------------

func recommendationPlaylistID(cluster int) string {
	return "mix-" + strconv.Itoa(cluster+1)
}
