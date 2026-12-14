package dialog

import (
	"fmt"
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func testModelOption() workspace.ConfigOption {
	return workspace.ConfigOption{
		ID:       "model",
		Name:     "Model",
		Category: "model",
		Current:  "zcode/GLM-5.3",
		Values: []workspace.ConfigOptionValue{
			{Value: "zcode/GLM-5.3-Flash", Label: "GLM 5.3 Flash", Description: "fast"},
			{Value: "zcode/GLM-5.3", Label: "GLM 5.3"},
		},
	}
}

func newModelsTestDialog(t *testing.T, option workspace.ConfigOption) *Models {
	t.Helper()
	sty := styles.CharmtonePantera()
	return NewModels(&common.Common{Styles: &sty}, option)
}

// drawModelsForTest lays the dialog out once so the lazy list knows its
// viewport and renders rows.
func drawModelsForTest(m *Models) {
	area := image.Rect(0, 0, 80, 25)
	scr := uv.NewScreenBuffer(80, 25)
	m.Draw(scr, area)
}

func TestModelsBuildsFromConfigOption(t *testing.T) {
	t.Parallel()

	m := newModelsTestDialog(t, testModelOption())
	require.Equal(t, 2, m.list.Len())

	selected, ok := m.list.SelectedItem().(*ModelItem)
	require.True(t, ok)
	require.Equal(t, "model:zcode/GLM-5.3", selected.ID(),
		"the agent's current value must be preselected")

	drawModelsForTest(m)

	require.Contains(t, m.list.Render(), "GLM 5.3 Flash")
	require.Contains(t, m.list.Render(), "GLM 5.3")
	require.Equal(t, "Model", m.option.Name)
}

func TestModelsEnterSelectsConfigOption(t *testing.T) {
	t.Parallel()

	m := newModelsTestDialog(t, testModelOption())

	action := m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	selectAction, ok := action.(ActionSelectConfigOption)
	require.True(t, ok, "enter must choose the value, got %T", action)
	require.Equal(t, "model", selectAction.OptionID)
	require.Equal(t, "zcode/GLM-5.3", selectAction.Value)

	m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyUp})
	action = m.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	selectAction, ok = action.(ActionSelectConfigOption)
	require.True(t, ok)
	require.Equal(t, "zcode/GLM-5.3-Flash", selectAction.Value)
}

func TestModelsGroupedOption(t *testing.T) {
	t.Parallel()

	option := workspace.ConfigOption{
		ID:       "model",
		Name:     "Model",
		Category: "model",
		Current:  "b/model-b",
		Groups: []workspace.ConfigOptionGroup{
			{Name: "Provider A", Values: []workspace.ConfigOptionValue{
				{Value: "a/model-a", Label: "Model A"},
			}},
			{Name: "Provider B", Values: []workspace.ConfigOptionValue{
				{Value: "b/model-b", Label: "Model B"},
			}},
		},
	}
	m := newModelsTestDialog(t, option)

	require.Equal(t, 2, m.list.Len())
	selected, ok := m.list.SelectedItem().(*ModelItem)
	require.True(t, ok)
	require.Equal(t, "model:b/model-b", selected.ID())
	drawModelsForTest(m)
	require.Contains(t, m.list.Render(), "Provider A")
	require.Contains(t, m.list.Render(), "Provider B")
}

func TestModelsFilterNarrowsItems(t *testing.T) {
	t.Parallel()

	m := newModelsTestDialog(t, testModelOption())
	drawModelsForTest(m)
	m.HandleMsg(tea.KeyPressMsg{Code: 'f', Text: "f"})

	selected, ok := m.list.SelectedItem().(*ModelItem)
	require.True(t, ok)
	require.Equal(t, "zcode/GLM-5.3-Flash", selected.Value(),
		"only the matching value must remain")
	require.Equal(t, 1, strings.Count(m.list.Render(), "GLM"),
		"the filtered-out value must not render")
}

func TestModelsNoCurrentSelectsFirst(t *testing.T) {
	t.Parallel()

	option := testModelOption()
	option.Current = ""
	m := newModelsTestDialog(t, option)

	selected, ok := m.list.SelectedItem().(*ModelItem)
	require.True(t, ok)
	require.Equal(t, "zcode/GLM-5.3-Flash", selected.Value())
}

func TestModelsMouseClickChoosesValue(t *testing.T) {
	t.Parallel()

	m := newModelsTestDialog(t, testModelOption())
	area := image.Rect(0, 0, 80, 25)
	scr := uv.NewScreenBuffer(80, 25)
	m.Draw(scr, area)
	require.False(t, m.listArea.Empty(), "the drawn list must expose its geometry for mouse events")

	// The first two rows of a group hold the header and the group's first
	// value.
	clickPoint := image.Pt(m.listArea.Min.X+1, m.listArea.Min.Y+1)
	action := m.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      clickPoint.X,
		Y:      clickPoint.Y,
		Button: tea.MouseLeft,
	}))
	require.Nil(t, action, "a single click only selects")

	action = m.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      clickPoint.X,
		Y:      clickPoint.Y,
		Button: tea.MouseLeft,
	}))
	selectAction, ok := action.(ActionSelectConfigOption)
	require.True(t, ok, "double click must choose the value, got %T", action)
	require.Equal(t, "zcode/GLM-5.3-Flash", selectAction.Value)
}

func TestModelsMouseWheelScrollsList(t *testing.T) {
	t.Parallel()

	option := workspace.ConfigOption{
		ID:       "model",
		Name:     "Model",
		Category: "model",
		Current:  "model-00",
	}
	for i := range 20 {
		option.Values = append(option.Values, workspace.ConfigOptionValue{
			Value: fmt.Sprintf("model-%02d", i),
			Label: fmt.Sprintf("Model %02d", i),
		})
	}
	m := newModelsTestDialog(t, option)
	area := image.Rect(0, 0, 80, 25)
	scr := uv.NewScreenBuffer(80, 25)
	m.Draw(scr, area)

	base := m.list.Offset()
	m.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: m.listArea.Min.X + 1, Y: m.listArea.Min.Y + 2},
		DeltaY: 3,
	})
	require.Equal(t, base+6, m.list.Offset(), "three wheel units must scroll six rows")

	// Wheel events outside the rendered list must not scroll.
	m.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: 0, Y: 0},
		DeltaY: 5,
	})
	require.Equal(t, base+6, m.list.Offset())
}

func TestModelsDrawsTitleAndLabels(t *testing.T) {
	t.Parallel()

	m := newModelsTestDialog(t, testModelOption())
	area := image.Rect(0, 0, 80, 25)
	scr := uv.NewScreenBuffer(80, 25)
	m.Draw(scr, area)

	rendered := screenText(scr)
	require.Contains(t, rendered, "Switch Model")
	require.Contains(t, rendered, "Model")
	require.Contains(t, rendered, "GLM 5.3 Flash")
	require.Contains(t, rendered, "fast")
}
