package capability

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStateTriState(t *testing.T) {
	t.Parallel()

	var zero State
	require.Equal(t, Unknown, zero, "the zero value must be Unknown")
	require.False(t, zero.Bool(), "Unknown must not read as true")
	require.False(t, Denied.Bool(), "Denied must not read as true")
	require.True(t, Advertised.Bool())

	require.Equal(t, "unknown", Unknown.String())
	require.Equal(t, "advertised", Advertised.String())
	require.Equal(t, "denied", Denied.String())
}

func TestObservationBoolNeverTurnsUnknownIntoTrue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		obs  Observation
		want bool
	}{
		{name: "unknown", obs: Observation{State: Unknown}, want: false},
		{name: "unknown with reason", obs: Observation{State: Unknown, Reason: "not probed"}, want: false},
		{name: "denied", obs: Observation{State: Denied, Reason: "not echoed"}, want: false},
		{name: "advertised", obs: Observation{State: Advertised}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, tt.obs.Bool())
		})
	}

	// A capability missing from the set, or explicitly Unknown, never
	// silently reads as true through the Set bool helper either.
	var empty Set
	require.False(t, empty.Bool(Queue))
	require.Equal(t, Unknown, empty.Get(Queue).State)
	require.False(t, empty.Has(Queue))

	withUnknown := New().Set(Queue, Observation{State: Unknown})
	require.False(t, withUnknown.Bool(Queue))
	withDenied := New().Set(Queue, Observation{State: Denied})
	require.False(t, withDenied.Bool(Queue))
	withAdvertised := New().Set(Queue, Observation{State: Advertised})
	require.True(t, withAdvertised.Bool(Queue))
}

func TestSourcesAndScope(t *testing.T) {
	t.Parallel()

	require.Equal(t, Source("initialize"), SourceInitialize)
	require.Equal(t, Source("session"), SourceSession)
	require.Equal(t, Source("probe"), SourceProbe)
	require.Equal(t, Source("default"), SourceDefault)
	require.Equal(t, Source("negotiation"), SourceNegotiation)
	require.Equal(t, Source("sideband"), SourceSideband)
	for _, source := range []Source{
		SourceInitialize, SourceSession, SourceProbe, SourceDefault, SourceNegotiation, SourceSideband,
	} {
		require.True(t, source.Valid())
	}
	require.False(t, Source("name").Valid())

	scope := NewScope("dsh", "0.1.0")
	require.Equal(t, "dsh", scope.Name)
	require.Equal(t, "0.1.0", scope.Version)
	require.Equal(t, "dsh@0.1.0", scope.String())
	require.False(t, scope.IsZero())
	require.Equal(t, scope, ParseScope("dsh@0.1.0"))
	require.Equal(t, "name", NewScope("name", "").String())
	require.Equal(t, "@1.2.3", NewScope("", "1.2.3").String())
	require.Empty(t, Scope{}.String())
	require.True(t, Scope{}.IsZero())
}

func TestSetCarriesProvenance(t *testing.T) {
	t.Parallel()

	scope := NewScope("dsh", "0.1.0")
	obs := Observation{
		State:  Denied,
		Source: SourceNegotiation,
		Scope:  scope,
		Reason: "agent did not echo queue",
	}
	set := New().Set(Queue, obs)
	got := set.Get(Queue)
	require.Equal(t, obs, got)
	require.Equal(t, Denied, got.State)
	require.Equal(t, SourceNegotiation, got.Source)
	require.Equal(t, scope, got.Scope)
	require.Equal(t, "dsh@0.1.0", got.Scope.String())
	require.Equal(t, "agent did not echo queue", got.Reason)
	require.True(t, got.Known(), "a denied observation is known")
}

func TestSetIsImmutableAndCopySafe(t *testing.T) {
	t.Parallel()

	base := New()
	require.Zero(t, base.Len())
	require.Nil(t, base.Entries())

	withQueue := base.Set(Queue, Observation{State: Advertised, Source: SourceNegotiation})
	require.False(t, base.Has(Queue), "Set must not mutate the receiver")
	require.True(t, withQueue.Has(Queue))

	withBoth := withQueue.With(
		Entry{Name: Steer, Observation: Observation{State: Denied, Source: SourceNegotiation}},
		Entry{Name: LoadSession, Observation: Observation{State: Advertised, Source: SourceInitialize}},
	)
	require.Equal(t, 1, withQueue.Len(), "With must not mutate its input")
	require.Equal(t, 3, withBoth.Len())
	require.Equal(t, Advertised, withBoth.Get(Queue).State)
	require.Equal(t, Denied, withBoth.Get(Steer).State)

	// Later entries in one With call win, without touching earlier sets.
	overridden := withBoth.With(Entry{Name: Queue, Observation: Observation{State: Denied}})
	require.Equal(t, Advertised, withQueue.Get(Queue).State)
	require.Equal(t, Denied, overridden.Get(Queue).State)

	// Entries returns a copy: mutating it cannot corrupt the set.
	entries := withBoth.Entries()
	entries[Queue] = Observation{State: Unknown}
	delete(entries, Steer)
	require.Equal(t, Advertised, withBoth.Get(Queue).State)
	require.True(t, withBoth.Has(Steer))

	// Without leaves the source untouched.
	withoutQueue := withBoth.Without(Queue)
	require.False(t, withoutQueue.Has(Queue))
	require.True(t, withBoth.Has(Queue))

	// Merge overlays another set without mutating either input.
	overlay := New().Set(Queue, Observation{State: Denied})
	merged := withBoth.Merge(overlay)
	require.Equal(t, Denied, merged.Get(Queue).State)
	require.True(t, merged.Has(Steer))
	require.Equal(t, Advertised, withBoth.Get(Queue).State)

	// There is no package-level mutable state: two empty sets are
	// independent and a zero-value set is usable.
	another := New()
	require.Zero(t, another.Len())
	require.Equal(t, Unknown, another.Get(Queue).State)
}

func TestUnavailableErrorReportsProvenance(t *testing.T) {
	t.Parallel()

	set := New().
		Set(Queue, Observation{
			State:  Denied,
			Source: SourceNegotiation,
			Scope:  NewScope("dsh", "0.4.1"),
			Reason: "client declared extension queue but agent did not echo it",
		}).
		Set(Steer, Observation{State: Advertised, Source: SourceNegotiation})

	err := set.Unavailable(Queue)
	require.Error(t, err)
	var unavailable *UnavailableError
	require.True(t, errors.As(err, &unavailable))
	require.Equal(t, Queue, unavailable.Capability)
	require.Equal(t, Denied, unavailable.Observation.State)
	require.Contains(t, err.Error(), "state=denied")
	require.Contains(t, err.Error(), "source=negotiation")
	require.Contains(t, err.Error(), "scope=dsh@0.4.1")
	require.Contains(t, err.Error(), "reason=client declared extension queue but agent did not echo it")

	// Unknown is also an honest unavailable answer, not a silent success.
	unknownErr := New().Unavailable(Steer)
	require.Error(t, unknownErr)
	require.Contains(t, unknownErr.Error(), "state=unknown")

	require.NoError(t, set.Unavailable(Steer))
}
