package controlplanev1

import "testing"

// TestListRegionsTypesExist verifies that buf generate produced the expected
// types for the ListRegions RPC and the two new Server fields.
func TestListRegionsTypesExist(t *testing.T) {
	_ = &ListRegionsRequest{}
	_ = &ListRegionsResponse{
		Regions: []*RegionInfo{},
	}
	_ = &RegionInfo{
		Region:    "na",
		Label:     "NA — Ashburn",
		Available: true,
		Capacity:  &CapacityResponse{},
	}
	_ = &Server{
		Region:    "na",
		NodeLabel: "x",
	}
}
