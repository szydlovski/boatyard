package spec

import "testing"

func TestIsReference(t *testing.T) {
	for v, want := range map[string]bool{
		"${{db.url}}": true, "${{ env.STRIPE_KEY }}": true, "${{db.crm.url}}": true, "${{secret-santa-db.url}}": true,
		"": false, "hunter2": false, "${{hunter2}}": false, "${{db.url}}x": false, "x${{db.url}}": false, "${{db.url}}\n": false,
		"pw\n${{db.url}}": false, "${{db.user}}:${{db.password}}": false, "postgres://app:pw@${{db.host}}/app": false, "${{db.url}": false, "${{a b.url}}": false,
	} {
		if IsReference(v) != want {
			t.Errorf("%q: want %v", v, want)
		}
	}
}
