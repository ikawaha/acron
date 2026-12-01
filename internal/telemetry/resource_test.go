package telemetry

import (
	"os"
	"testing"

	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
)

// The instance is the one OTEL_RESOURCE_ATTRIBUTES gives, or else the name
// of the daemon, or else the host name.
func TestNewResource(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct{ env, name, want string }{
		{"", "", host},
		{"deployment.environment=test", "", host},
		{"service.instance.id=demo", "", "demo"},
		{"", "staging", "staging"},
		{"service.instance.id=demo", "staging", "demo"},
	} {
		t.Setenv("OTEL_RESOURCE_ATTRIBUTES", tc.env)
		res, err := newResource("v1", tc.name)
		if err != nil {
			t.Fatal(err)
		}
		set := res.Set()
		id, _ := set.Value(semconv.ServiceInstanceIDKey)
		name, _ := set.Value(semconv.ServiceNameKey)
		if id.AsString() != tc.want || name.AsString() != "acron" {
			t.Errorf("%q, name %q: instance %q, service %q; want %q, acron", tc.env, tc.name, id.AsString(), name.AsString(), tc.want)
		}
	}
}
