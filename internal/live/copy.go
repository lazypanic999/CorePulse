package live

import "slices"

// clonePrediction separates engine history from every caller-owned result.
// Values nested inside maps, slices and pointers must not escape by reference.
func clonePrediction(p Prediction) Prediction {
	if p.Features != nil {
		features := make(map[string]*float64, len(p.Features))
		for name, value := range p.Features {
			if value == nil {
				features[name] = nil
				continue
			}
			copied := *value
			features[name] = &copied
		}
		p.Features = features
	}
	p.Result.Outputs = slices.Clone(p.Result.Outputs)
	p.Result.Scores = slices.Clone(p.Result.Scores)
	if p.Correct != nil {
		correct := *p.Correct
		p.Correct = &correct
	}
	if p.Truth.StartedAt != nil {
		started := *p.Truth.StartedAt
		p.Truth.StartedAt = &started
	}
	return p
}
