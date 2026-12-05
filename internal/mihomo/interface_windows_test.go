package mihomo

import "testing"

func TestChoosePhysicalRouteRejectsAmbiguousAndSelectsBest(t *testing.T) {
	if _, err := choosePhysicalRoute(nil); err == nil {
		t.Fatal("accepted no route")
	}
	if _, err := choosePhysicalRoute([]physicalRoute{{Name: "a", Metric: 10}, {Name: "b", Metric: 10}}); err == nil {
		t.Fatal("accepted ambiguous routes")
	}
	name, err := choosePhysicalRoute([]physicalRoute{{Name: "b", Metric: 20}, {Name: "a", Metric: 10}, {Name: "a", Metric: 30}})
	if err != nil || name != "a" {
		t.Fatalf("name=%q err=%v", name, err)
	}
}
