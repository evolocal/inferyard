package scoring

import "slices"

var VisionCategories = []string{
	"vision_ocr",
	"vision_chart",
	"vision_struct",
	"vision_spatial",
	"vision_dev_multi",
}

func IsVisionCategory(category string) bool {
	return slices.Contains(VisionCategories, category)
}

func EffectiveScoringCategory(item map[string]any) string {
	cat := stringField(item, "category")
	if IsVisionCategory(cat) {
		if st := stringField(item, "scoring_type"); st != "" {
			return st
		}
	}
	return cat
}
