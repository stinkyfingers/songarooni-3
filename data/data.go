package data

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"songarooni/config"
	"sort"
	"strings"
	"time"
)

type Data struct {
	Features []Feature
}

type Feature struct {
	ID              int              `json:"id"`
	Title           string           `json:"title"`
	Category        string           `json:"category,omitempty"`
	Dir             string           `json:"dir"`
	Formula         string           `json:"formula"`
	Path            string           `json:"path"`
	Tempo           int              `json:"tempo"`
	Artist          string           `json:"artist,omitempty"`
	Genre           string           `json:"genre,omitempty"`
	Year            string           `json:"year,omitempty"`
	Frequency       int              `json:"frequency"`
	HoldDuration    time.Duration    `json:"hold_duration"` // only used for live_video category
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

func NewData() *Data {
	return &Data{
		Features: []Feature{},
	}
}

// func LoadJSON(filename, dataDir string, defaultLength time.Duration, cameraNames []string) (*Data, error) {
func LoadJSON(cfg config.Config) (*Data, error) {
	file, err := os.Open(cfg.DataFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	data := NewData()
	err = json.NewDecoder(file).Decode(&data.Features)
	if err != nil {
		return nil, err
	}

	err = data.PurgeCategory(cfg.MediaDir, "candid")
	if err != nil {
		return nil, err
	}

	var filteredFeatures []Feature

	for _, feature := range data.Features {
		feature.Path = filepath.Join(cfg.MediaDir, feature.Dir)

		if feature.Formula != "" {
			err = feature.GetFeatureItemsByFormula(cfg.MediaDir)
		} else {
			err = feature.GetFeatureItems(cfg.SlideIntervalSeconds, cfg.CameraNames())
		}
		if err != nil {
			// GetFeatureItems already returns nil (not an error) for a
			// structural category's missing/empty directory — a non-nil
			// error here always means a real problem (or a plain song
			// with no directory at all), so it's always dropped.
			log.Printf("slide validation: %s: %s", feature.Title, err)
			continue
		}
		filteredFeatures = append(filteredFeatures, feature)
	}

	sort.Slice(filteredFeatures, func(i, j int) bool {
		return strings.ToLower(filteredFeatures[i].Title) < strings.ToLower(filteredFeatures[j].Title)
	})
	data.Features = filteredFeatures
	return data, nil
}

// GetCategoryFrequencyForFeature returns the category_config frequency for a feature, falling back to the category's frequency
func (d *Data) GetCategoryFrequencyForFeature(featureID int, category string) int {
	var featureCategoryFrequency *int
	var categoryFrequency int
	for _, feature := range d.Features {
		if feature.ID == featureID {
			for _, featureCategory := range feature.CategoryConfigs {
				if featureCategory.Category == category {
					featureCategoryFrequency = &featureCategory.Frequency
				}
			}
		}
		if feature.Category == category {
			categoryFrequency = feature.Frequency
		}
	}
	if featureCategoryFrequency != nil {
		return *featureCategoryFrequency
	}
	return categoryFrequency
}

func (d *Data) PurgeCategory(dataDir, dir string) error {
	path := filepath.Join(dataDir, dir)
	entries, err := os.ReadDir(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		err = os.Remove(filepath.Join(path, entry.Name()))
		if err != nil {
			return err
		}
	}

	return nil
}

func (d *Data) GetFeature(id int) (*Feature, error) {
	for i := range d.Features {
		if d.Features[i].ID == id {
			return &d.Features[i], nil
		}
	}
	return nil, fmt.Errorf("feature not found")
}

func (f *Feature) GetFeatureItemsByFormula(dataDir string) error {
	switch f.Formula {
	case "all_videos":
		err := filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
			} else {
				if ext, ok := supportedImageExts[filepath.Ext(path)]; ok && ext == "video" {
					length, err := MP4Duration(path)
					if err != nil {
						return fmt.Errorf("slide validation: error reading video duration for %s", path)
					}
					featureItemPath, err := filepath.Rel(dataDir, path)
					if err != nil {
						return err
					}
					f.FeatureItems = append(f.FeatureItems, FeatureItem{Path: featureItemPath, Length: length})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		rand.Shuffle(len(f.FeatureItems), func(i, j int) {
			f.FeatureItems[i], f.FeatureItems[j] = f.FeatureItems[j], f.FeatureItems[i]
		})
	default:
		return fmt.Errorf("unknown formula %s for %s", f.Formula, f.Dir)
	}
	return nil
}

func (f *Feature) GetFeatureItems(defaultLength time.Duration, cameraNames []string) error {
	// live_video category: one synthetic FeatureItem per configured camera,
	// sentinel-pathed "live_video:<name>" (see show/display.go's
	// liveVideoPathPrefix and show/web/app.js's LIVE_VIDEO_PATH_PREFIX,
	// which both parse that same convention). The existing round-robin
	// index (IncrementFeatureItemIndex, used by cycle() for every category)
	// cycles through this list one camera at a time across repeated
	// appearances — no new cycling logic needed here.
	if f.Category == "live_video" {
		for _, name := range cameraNames {
			f.FeatureItems = append(f.FeatureItems, FeatureItem{
				Path:   "live_video:" + name,
				Length: f.HoldDuration,
			})
		}
		return nil
	}
	// general slideshow stuff
	if f.Path == "" {
		return nil
	}
	info, err := os.Stat(f.Path)
	if err != nil {
		// A structural category (logo/commercials/candid/...) tolerates its
		// directory not existing at all exactly like it tolerates an empty
		// one below — both just mean "nothing to show yet," not an error.
		// A plain song's directory missing entirely is a real problem
		// (LoadJSON drops the row), so only categorized rows get this pass.
		if os.IsNotExist(err) && f.Category != "" {
			log.Printf("category directory not found: %s: %s\n", f.Category, f.Path)
			return nil
		}
		return fmt.Errorf("slide directory not found: %s: %w", f.Path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", f.Path)
	}

	entries, err := os.ReadDir(f.Path)
	if err != nil {
		return fmt.Errorf("reading slide directory %s: %w", f.Path, err)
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
				length, err = MP4Duration(filepath.Join(f.Path, e.Name()))
				if err != nil {
					log.Println("slide validation: error reading video duration for", e.Name(), ":", err)
				}
			}
			featureItems = append(featureItems, FeatureItem{
				Path:   filepath.Join(f.Dir, e.Name()), // relative to slideDir, not absolute
				Length: length,
			})
		}
	}
	if len(featureItems) == 0 {
		if f.Category == "" {
			return fmt.Errorf("no supported image files (.png, .jpg, .jpeg, .gif) in %s", f.Path)
		} else {
			log.Printf("empty category: %s\n", f.Category)
		}
	}
	rand.Shuffle(len(featureItems), func(i, j int) {
		featureItems[i], featureItems[j] = featureItems[j], featureItems[i]
	})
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

func (f *FeatureItem) IsVideo() bool {
	if ext, ok := supportedImageExts[filepath.Ext(f.Path)]; ok && ext == "video" {
		return true
	}
	return false
}
