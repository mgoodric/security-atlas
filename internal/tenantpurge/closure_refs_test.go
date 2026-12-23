package tenantpurge

import "testing"

func TestSortedRefs(t *testing.T) {
	t.Parallel()
	got := sortedRefs(map[TableRef]bool{
		{Schema: "public", Name: "risks"}:    true,
		{Schema: "public", Name: "controls"}: true,
		{Schema: "audit", Name: "events"}:    true,
	})
	want := []string{"audit.events", "controls", "risks"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i].String() != w {
			t.Errorf("got[%d] = %s, want %s", i, got[i], w)
		}
	}
}

func TestJoinOn_UsesTheGivenAliases(t *testing.T) {
	t.Parallel()
	fk := ForeignKey{ChildCols: []string{"a", "tenant_id"}, ParentCols: []string{"id", "tenant_id"}}
	if got, want := joinOn(fk, "t", "p"), `t."a" = p."id" AND t."tenant_id" = p."tenant_id"`; got != want {
		t.Errorf("joinOn = %q, want %q", got, want)
	}
}
