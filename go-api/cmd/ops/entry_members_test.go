package main

import "testing"

func TestEntryMembersRejectsInvalidScopeBeforeOpeningDatabase(t *testing.T) {
	for _, args := range [][]string{
		{"--group=1", "--paths"}, {"--group=0"}, {"--group=-1"}, {"--group=0", "--rollback", "--confirm=previous"},
		{"--group=3", "--group=0"}, {"--rollback", "3"},
	} {
		if err := runEntryMembers(args); err == nil || err.Error() != "入口转换参数无效" {
			t.Fatalf("scope %v accepted or resolved a database: %v", args, err)
		}
	}
}
