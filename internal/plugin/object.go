package plugin

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	sdk "github.com/bornholm/lightness/sdk/plugin"
	"github.com/bornholm/lightness/sdk/plugin/pluginv1"
)

// Bounds of what a plugin says of an object and shows in a preview.
const (
	maxReportCounters  = 12
	maxReportRunes     = 1000
	maxShortRunes      = 300
	maxConfirmationKey = 256
	maxTableColumns    = 8
	maxTableRows       = 500
)

// Object is one object given to a plugin. Its values are checked by the
// caller.
type Object struct {
	ID        string
	Type      string
	Name      string
	Values    json.RawMessage
	Confirmed string
	// Group and Settings are the ones of the person the object belongs to.
	Group    string
	Settings json.RawMessage
}

func objectsToProto(objects []Object) ([]*pluginv1.Object, int) {
	out := make([]*pluginv1.Object, 0, len(objects))
	size := 0
	for _, o := range objects {
		// The framing of the fields counts too.
		size += len(o.ID) + len(o.Type) + len(o.Name) + len(o.Values) + len(o.Confirmed) + len(o.Group) + len(o.Settings) + 32
		out = append(out, &pluginv1.Object{Id: o.ID, Type: o.Type, Name: o.Name, Values: o.Values, Confirmed: o.Confirmed, Group: o.Group, Settings: o.Settings})
	}

	return out, size
}

var states = map[pluginv1.JobReport_State]sdk.State{
	pluginv1.JobReport_STATE_READY: sdk.StateReady, pluginv1.JobReport_STATE_WORKING: sdk.StateWorking,
	pluginv1.JobReport_STATE_WARNING: sdk.StateWarning, pluginv1.JobReport_STATE_ERROR: sdk.StateError,
}

// report hands the state of an object to the caller. One for an object the
// run does not have is dropped, as are the ones of a preview.
func (j *jobSession) report(report *pluginv1.JobReport) {
	if j.run.Report == nil || j.table != nil {
		return
	}

	known := false
	for _, object := range j.objects {
		known = known || object.GetId() == report.GetObjectId()
	}
	state, ok := states[report.GetState()]
	if !known || !ok {
		return
	}

	out := sdk.Report{State: state, Message: short(report.GetMessage(), maxReportRunes)}
	for i, counter := range report.GetCounters() {
		if i == maxReportCounters {
			break
		}
		out.Counters = append(out.Counters, sdk.Counter{Label: short(counter.GetLabel(), maxShortRunes), Value: counter.GetValue(), Bytes: counter.GetBytes()})
	}
	// A key that was cut would not be the one the plugin looks for.
	if c := report.GetConfirmation(); c != nil && c.GetKey() != "" && len(c.GetKey()) <= maxConfirmationKey && utf8.ValidString(c.GetKey()) {
		out.Confirmation = &sdk.Confirmation{Key: c.GetKey(), Message: short(c.GetMessage(), maxReportRunes)}
	}

	j.run.Report(report.GetObjectId(), out)
}

func readTable(table *pluginv1.JobTable) sdk.Table {
	out := sdk.Table{Message: short(table.GetMessage(), maxReportRunes)}
	for i, column := range table.GetColumns() {
		if i == maxTableColumns {
			break
		}
		out.Columns = append(out.Columns, short(column, maxShortRunes))
	}
	for i, row := range table.GetRows() {
		if i == maxTableRows {
			break
		}
		// Each row has the cells of the columns, no more and no less.
		cells := make([]string, len(out.Columns))
		for c := range cells {
			if c < len(row.GetCells()) {
				cells[c] = short(row.GetCells()[c], maxShortRunes)
			}
		}
		out.Rows = append(out.Rows, cells)
	}

	return out
}

// short bounds a text of a plugin meant for people.
func short(text string, limit int) string {
	text = strings.ToValidUTF8(text, "�")
	if utf8.RuneCountInString(text) > limit {
		text = string([]rune(text)[:limit-1]) + "…"
	}

	return text
}
