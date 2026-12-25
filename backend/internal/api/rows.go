package api

import "github.com/f1nn17/vinaire/backend/internal/rows"

// The list rows and their status rules live in internal/rows, which the live stream uses too; these names keep the handlers
// (and their tests) reading as before.
type (
	WorkloadRow   = rows.WorkloadRow
	NodeRow       = rows.NodeRow
	ResourceUsage = rows.ResourceUsage
	StatusColor   = rows.StatusColor
)

const (
	StatusOK   = rows.StatusOK
	StatusWarn = rows.StatusWarn
	StatusErr  = rows.StatusErr
)

var (
	PodRow         = rows.PodRow
	DeploymentRow  = rows.DeploymentRow
	StatefulSetRow = rows.StatefulSetRow
	DaemonSetRow   = rows.DaemonSetRow
	JobRow         = rows.JobRow
	NodeRowOf      = rows.NodeRowOf

	formatMilli     = rows.FormatMilli
	formatMebibytes = rows.FormatMebibytes
	formatQuantity  = rows.FormatQuantity
	marshalYAML     = rows.MarshalYAML

	detailHref     = rows.DetailHref
	formatAge      = rows.FormatAge
	readyStatus    = rows.ReadyStatus
	podReadyCount  = rows.PodReadyCount
	podRestarts    = rows.PodRestarts
	podStatus      = rows.PodStatus
	nodeStatus     = rows.NodeStatus
	waitingColor   = rows.WaitingColor
	nodeRoles      = rows.NodeRoles
	jobCompletions = rows.JobCompletions
	jobStatus      = rows.JobStatus
)
