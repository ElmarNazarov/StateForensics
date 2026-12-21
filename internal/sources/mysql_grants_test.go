package sources

import (
	"reflect"
	"testing"
)

// SF-NFR-13 / T-04: the MySQL least-privilege check finds write privileges on approved tables
// in SHOW GRANTS output: global, database (including LIKE wildcards), table and column grants;
// SELECT-only and other databases' grants do not count.
func TestMySQLGrantsDetectWritePrivileges(t *testing.T) {
	tables := []string{"order_lines", "orders", "other.items"}
	cases := []struct {
		grants []string
		want   []string
	}{
		{[]string{"GRANT USAGE ON *.* TO `ro`@`%`", "GRANT SELECT ON `erp`.* TO `ro`@`%`"}, nil},
		{[]string{"GRANT SELECT, INSERT ON `erp`.* TO `w`@`%`"}, []string{"order_lines", "orders"}},
		{[]string{"GRANT ALL PRIVILEGES ON *.* TO `root`@`%` WITH GRANT OPTION"}, tables},
		{[]string{"GRANT UPDATE (`qty`) ON `erp`.`order_lines` TO `c`@`%`"}, []string{"order_lines"}},
		{[]string{"GRANT DELETE ON `er%`.* TO `p`@`%`"}, []string{"order_lines", "orders"}},
		{[]string{"GRANT SELECT ON `erp`.* TO `ro`@`%`", "GRANT DROP ON `other`.* TO `ro`@`%`"}, []string{"other.items"}},
		{[]string{"GRANT INSERT ON `erp_archive`.* TO `a`@`%`"}, nil},
		{[]string{"GRANT `reader`@`%` TO `ro`@`%`"}, nil},
	}
	for i, c := range cases {
		if got := grantedWriteTables(c.grants, "erp", tables); !reflect.DeepEqual(got, c.want) {
			t.Errorf("case %d %v: got %v, want %v", i, c.grants, got, c.want)
		}
	}
}
