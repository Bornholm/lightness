package plugin

import (
	"encoding/json"

	"github.com/bornholm/lightness/sdk/plugin/pluginv1"
	"github.com/pkg/errors"
)

// MaxObjectsBytes bounds the objects of one call or of one run, all together.
const MaxObjectsBytes = 8 << 20

// Object is one object of a type the plugin declared, with its values
// checked and complete.
type Object struct {
	// ID is opaque, and the same for the life of the object.
	ID   string
	Type string
	Name string
	// Values is a JSON object with one value per field: see Bind.
	Values json.RawMessage
	// Confirmed is, in a job, the key of the last Confirmation of this object
	// somebody accepted.
	Confirmed string
	// Group is, in a job, an opaque value, the same for every object of one
	// person. It is empty for an object of the instance.
	Group string
	// Settings are, in a job, the settings the policies give that person, as
	// in Call. They are nil for an object of the instance.
	Settings json.RawMessage
}

// BindSettings decodes the settings of the person the object belongs to. It
// leaves v as it is for an object of the instance.
func (o Object) BindSettings(v any) error {
	if len(o.Settings) == 0 {
		return nil
	}

	return errors.Wrap(json.Unmarshal(o.Settings, v), "decode the settings of the object")
}

// Bind decodes the values of the object into v.
func (o Object) Bind(v any) error {
	return errors.Wrap(json.Unmarshal(o.Values, v), "decode the object")
}

func objectsFromProto(objects []*pluginv1.Object) []Object {
	out := make([]Object, 0, len(objects))
	for _, o := range objects {
		out = append(out, Object{
			ID: o.GetId(), Type: o.GetType(), Name: o.GetName(), Values: json.RawMessage(o.GetValues()), Confirmed: o.GetConfirmed(),
			Group: o.GetGroup(), Settings: json.RawMessage(o.GetSettings()),
		})
	}

	return out
}

// State says where an object stands after a job.
type State string

const (
	StateReady State = "ready"
	// StateWorking means usable, but not up to date or not complete.
	StateWorking State = "working"
	StateWarning State = "warning"
	StateError   State = "error"
)

var stateToProto = map[State]pluginv1.JobReport_State{
	StateReady: pluginv1.JobReport_STATE_READY, StateWorking: pluginv1.JobReport_STATE_WORKING,
	StateWarning: pluginv1.JobReport_STATE_WARNING, StateError: pluginv1.JobReport_STATE_ERROR,
}

// Report says where an object stands, in the pages of lightness. The last one
// stays until the next one, from one run to another.
type Report struct {
	State    State
	Message  string
	Counters []Counter
	// Confirmation asks somebody to accept something. The job does not wait:
	// a later run finds the key in Object.Confirmed. Nil withdraws the
	// request, and the answer it had: made again, it needs another answer.
	Confirmation *Confirmation
}

// Counter is a number shown with a report.
type Counter struct {
	Label string
	Value int64
	// Bytes shows the value as a size.
	Bytes bool
}

// Confirmation is a request to accept something.
type Confirmation struct {
	// Key names what is asked. A new key asks again.
	Key string
	// Message says what accepting does.
	Message string
}

// Report sends the state of an object of this run.
func (r *JobRun) Report(objectID string, report Report) error {
	state, ok := stateToProto[report.State]
	if !ok {
		return errors.Errorf("unknown state %q", report.State)
	}

	message := &pluginv1.JobReport{ObjectId: objectID, State: state, Message: report.Message}
	for _, counter := range report.Counters {
		message.Counters = append(message.Counters, &pluginv1.JobCounter{Label: counter.Label, Value: counter.Value, Bytes: counter.Bytes})
	}
	if c := report.Confirmation; c != nil {
		message.Confirmation = &pluginv1.JobConfirmation{Key: c.Key, Message: c.Message}
	}

	return r.send(&pluginv1.JobPluginMessage{Message: &pluginv1.JobPluginMessage_Report{Report: message}})
}

// Table is what a preview shows.
type Table struct {
	Columns []string
	Rows    [][]string
	// Message says what the table does not, or why there is none.
	Message string
}

func (t Table) proto() *pluginv1.JobTable {
	table := &pluginv1.JobTable{Columns: t.Columns, Message: t.Message}
	for _, row := range t.Rows {
		table.Rows = append(table.Rows, &pluginv1.JobRow{Cells: row})
	}

	return table
}
