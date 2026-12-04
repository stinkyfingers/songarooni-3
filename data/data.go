package data

import (
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Data []Feature

type Feature struct {
	ID              int              `json:"id"`
	Title           string           `json:"title"`
	Category        string           `json:"category,omitempty"`
	Path            string           `json:"path"`
	Tempo           int              `json:"tempo"`
	Artist          string           `json:"artist,omitempty"`
	Genre           string           `json:"genre,omitempty"`
	Year            string           `json:"year,omitempty"`
	Frequency       int              `json:"frequency"`
	FeatureItems    []FeatureItem    `json:"feature_data,omitempty"`
	CategoryConfigs []CategoryConfig `json:"category_configs"`

	featureItemIndex *int `json:"-"`
}

type CategoryConfig struct {
	Category  string `json:"category"`
	Frequency int    `json:"frequency"`
}

type FeatureItem struct {
	Path   string        `json:"path"`
	Length time.Duration `json:"length"`
}

var supportedImageExts = map[string]string{
	".png": "image", ".jpg": "image", ".jpeg": "image", ".gif": "image", ".mp4": "video",
}

func LoadJSON(filename, dataDir string, defaultLength time.Duration) (Data, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var data Data
	err = json.NewDecoder(file).Decode(&data)
	if err != nil {
		return nil, err
	}

	err = data.PurgeCategory(dataDir, "candid")
	if err != nil {
		return nil, err
	}

	var filteredFeatures []Feature

	for _, feature := range data {
		if err := feature.GetFeatureItems(dataDir, defaultLength); err != nil {
			// A row carrying one of the structural categories (default,
			// logo, commercials, candid) must stay in the catalog
			if feature.Category != "" {
				filteredFeatures = append(filteredFeatures, feature)
			} else {
				log.Printf("slide validation: %s: %s", feature.Title, err)
			}
		} else {
			filteredFeatures = append(filteredFeatures, feature)
		}
	}

	sort.Slice(filteredFeatures, func(i, j int) bool {
		return strings.ToLower(filteredFeatures[i].Title) < strings.ToLower(filteredFeatures[j].Title)
	})
	data = filteredFeatures
	return data, nil
}

// GetCategoryFrequencyForFeature returns the category_config frequency for a feature, falling back to the category's frequency
func (d *Data) GetCategoryFrequencyForFeature(featureID int, category string) int {
	var featureCategoryFrequency int
	var categoryFrequency int
	for _, feature := range *d {
		if feature.ID == featureID {
			for _, featureCategory := range feature.CategoryConfigs {
				if featureCategory.Category == category {
					featureCategoryFrequency = featureCategory.Frequency
				}
			}
		}
		if feature.Category == category {
			categoryFrequency = feature.Frequency
		}
	}
	if featureCategoryFrequency > 0 {
		return featureCategoryFrequency
	}
	return categoryFrequency
}

func (d *Data) PurgeCategory(dataDir, category string) error {
	for _, feature := range *d {
		if feature.Category != category {
			continue
		}
		dir := filepath.Join(dataDir, feature.Path)
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		for _, entry := range entries {
			err = os.Remove(filepath.Join(dir, entry.Name()))
			if err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func (f *Feature) GetFeatureItems(dataDir string, defaultLength time.Duration) error {
	dir := filepath.Join(dataDir, f.Path)
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("slide directory not found: %s", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", dir)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading slide directory %s: %w", dir, err)
	}

	var featureItems []FeatureItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		// Skip dotfiles
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if typ, ok := supportedImageExts[strings.ToLower(filepath.Ext(e.Name()))]; ok {
			length := defaultLength
			if typ == "video" {
				length, err = MP4Duration(filepath.Join(dir, e.Name()))
				if err != nil {
					log.Println("slide validation: error reading video duration for", e.Name(), ":", err)
				}
			}
			featureItems = append(featureItems, FeatureItem{
				Path:   filepath.Join(f.Path, e.Name()), // relative to slideDir, not absolute
				Length: length,
			})
		}
	}
	if len(featureItems) == 0 {
		return fmt.Errorf("no supported image files (.png, .jpg, .jpeg, .gif) in %s", dir)
	}
	for i := len(featureItems) - 1; i > 0; i-- {
		j := rand.Intn(i + 1)
		featureItems[i], featureItems[j] = featureItems[j], featureItems[i]
	}
	f.FeatureItems = featureItems
	return nil
}

func (f *Feature) GetCategoryConfig(category string) *CategoryConfig {
	for _, categoryConfig := range f.CategoryConfigs {
		if categoryConfig.Category == category {
			return &categoryConfig
		}
	}
	return nil
}

// IncrementFeatureItemIndex advances the index
func (f *Feature) IncrementFeatureItemIndex() {
	if f.featureItemIndex == nil {
		var index int
		f.featureItemIndex = &index
	}
	*f.featureItemIndex++
	if *f.featureItemIndex >= len(f.FeatureItems) {
		*f.featureItemIndex = 0
	}
}

func (f *Feature) GetFeatureItemIndex() int {
	if f.featureItemIndex == nil {
		var index int
		f.featureItemIndex = &index
	}
	return *f.featureItemIndex
}
