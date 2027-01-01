package jobs

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/pkg/identity"
)

// operationLabels names the routes of this adapter. The key is the pattern of
// the route.
//
//nolint:gochecknoglobals // A fixed table; Go has no constant maps.
var operationLabels = map[string]apidesc.Label{
	apidesc.Pattern(http.MethodGet, "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"): apidesc.Name(
		"getJob",
		"jobs",
	).WithETag().On(apidesc.KindUnit).WithBodies(apidesc.NoBody, jobSchema),
	apidesc.Pattern(http.MethodGet, jobsPath): apidesc.Name("listJobs", "jobs").On(apidesc.KindUnit).WithQuery(
		apidesc.StringParam("unit", "Keeps the jobs of the unit with this unit ID."),
		apidesc.StringParam("status", "Keeps the jobs in this state. One of the states must match.").Repeat(),
		apidesc.StringParam("purpose", "Keeps the jobs with this purpose. The only value is drift-check."),
		apidesc.StringParam("trigger", "Keeps the jobs that this run trigger started."),
		apidesc.IntegerParam("pageSize", "The largest number of jobs on the page."),
		apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same query."),
	).WithBodies(apidesc.NoBody, jobListSchema),
	apidesc.Pattern(http.MethodGet, logPath): apidesc.Name("getJobLog", "jobs").On(apidesc.KindUnit).WithQuery(
		apidesc.IntegerParam("after", "The seq of the last entry that the client has. The stream starts after it."),
	).WithBodies(apidesc.NoBody, apidesc.Typed[logEntry]("JobLogEntry")),
	apidesc.Pattern(http.MethodGet, proxyRecordsPath): apidesc.Name(
		"listJobProxyRecords",
		"jobs",
	).On(apidesc.KindUnit).WithQuery(
		apidesc.StringParam("phase", "The phase of the job: plan, apply or deliver."),
		apidesc.IntegerParam("after", "The seq of the last record that the client has. The page starts after it."),
		apidesc.IntegerParam("limit", "The largest number of records on the page."),
	).WithBodies(apidesc.NoBody, apidesc.Typed[proxyRecordsResponse](
		"JobProxyRecords",
		apidesc.Named[proxyRecordResponse]("JobProxyRecord"),
		apidesc.DeclareOpenEnum[recordEnd]("JobProxyRecordEnd", string(endRecorded), string(endNotRecorded),
			string(endNotRead)),
	)),
	apidesc.Pattern(http.MethodGet, planSummaryPath): apidesc.Name(
		"getJobPlanSummary",
		"jobs",
	).On(apidesc.KindUnit).WithQuery(planPageParams()...).WithBodies(apidesc.NoBody, planSummarySchema()),
	apidesc.Pattern(http.MethodPost, planRevealPath): apidesc.Name(
		"revealJobPlan",
		"jobs",
	).On(apidesc.KindUnit).WithQuery(planPageParams()...).WithBodies(
		apidesc.Typed[planRevealBody]("RevealJobPlanRequest"), planSummarySchema(),
	),
	// The answer is the raw bytes of the recovery file, with the media type
	// application/octet-stream. The description holds JSON bodies only, so it
	// does not show this body.
	apidesc.Pattern(http.MethodGet, unstoredStatePath): apidesc.Name(
		"getJobUnstoredState",
		"jobs",
	).WithStatus(http.StatusOK).On(apidesc.KindUnit).WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodPost, unstoredStateStorePath): apidesc.Name(
		"storeJobUnstoredState",
		"jobs",
	).On(apidesc.KindUnit).WithBodies(
		apidesc.Typed[unstoredStoreBody]("StoreJobUnstoredStateRequest"), jobSchema,
	),
	apidesc.Pattern(http.MethodPost, "/api/dustpan/v1/namespaces/{namespace}/jobs"): apidesc.Name(
		"startJob",
		"jobs",
	).WithStatus(http.StatusCreated).WithETag().On(apidesc.KindUnit).WithBodies(apidesc.Typed[startBody](
		"StartJobRequest",
		apidesc.Named[unitRequest]("JobUnitRequest"),
		apidesc.Named[locationRequest]("JobLocationRequest"),
		apidesc.Named[editRequest]("JobEdit"),
	), jobSchema),
	apidesc.Pattern(http.MethodGet, editsPath): apidesc.Name("getJobEdits", "jobs").On(apidesc.KindUnit).
		WithBodies(apidesc.NoBody, apidesc.Typed[editsResponse](
			"JobEdits", apidesc.Named[editValueResponse]("JobEditValue"),
		)),
	apidesc.Pattern(http.MethodPost, approvalsPath): apidesc.Name(
		"approveJob",
		"jobs",
	).WithStatus(http.StatusCreated).WithETag().On(apidesc.KindUnit).WithBodies(apidesc.Typed[approveBody](
		"ApproveJobRequest",
		apidesc.Named[bindingBody]("JobPlanBinding"),
	), jobSchema),
	apidesc.Pattern(http.MethodPost, cancelPath): apidesc.Name(
		"cancelJob",
		"jobs",
	).WithETag().On(apidesc.KindUnit).WithBodies(apidesc.Typed[cancelBody]("CancelJobRequest"), jobSchema),
	apidesc.Pattern(http.MethodPost, confirmationsPath): apidesc.Name(
		"confirmJob",
		"jobs",
	).WithStatus(http.StatusCreated).WithETag().On(apidesc.KindUnit).WithBodies(apidesc.Typed[confirmBody](
		"ConfirmJobRequest",
		apidesc.Named[bindingBody]("JobPlanBinding"),
	), jobSchema),
	apidesc.Pattern(http.MethodPost, applyStartsPath): apidesc.Name(
		"startJobApply",
		"jobs",
	).WithStatus(http.StatusCreated).WithETag().On(apidesc.KindUnit).WithBodies(apidesc.Typed[startApplyBody](
		"StartJobApplyRequest",
	), jobSchema),
	apidesc.Pattern(http.MethodPost, redactPath): apidesc.Name(
		"redactJobLog",
		"jobs",
	).On(apidesc.KindUnit).WithBodies(apidesc.Typed[redactBody](
		"RedactJobLogRequest",
		apidesc.Named[substitutionBody]("JobLogSubstitution"),
		apidesc.DescribeField[substitutionBody]("match", matchDescription),
	), apidesc.Typed[redactResponse]("RedactJobLogResponse", apidesc.Named[logRef]("JobLog"))),
	apidesc.Pattern(http.MethodGet, freezesPath): apidesc.Name(
		"listFreezes",
		"freezes",
	).On(apidesc.KindNamespace).WithQuery(
		apidesc.IntegerParam("pageSize", "The largest number of freezes on the page."),
		apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same namespace."),
	).WithBodies(apidesc.NoBody, apidesc.Typed[listFreezesResponse](
		"ListFreezesResponse",
		apidesc.Named[freezeResponse]("Freeze"),
	)),
	apidesc.Pattern(http.MethodPost, freezesPath): apidesc.Name(
		"createFreeze",
		"freezes",
	).WithStatus(http.StatusCreated).On(apidesc.KindNamespace).WithBodies(
		apidesc.Typed[freezeBody]("CreateFreezeRequest"),
		apidesc.Typed[freezeResponse]("Freeze"),
	),
	apidesc.Pattern(http.MethodPost, currentFreezeEndPath): apidesc.Name(
		"endFreeze",
		"freezes",
	).On(apidesc.KindNamespace).WithBodies(apidesc.NoBody, apidesc.Typed[freezeResponse]("Freeze")),
}

// planPageParams are the query parameters of the plan routes.
func planPageParams() []apidesc.QueryParam {
	return []apidesc.QueryParam{
		apidesc.IntegerParam("pageSize", "The largest number of changes on the page."),
		apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same plan."),
	}
}

// planSummarySchema is the body that the plan routes answer with.
func planSummarySchema() apidesc.Body {
	return apidesc.Typed[planSummaryResponse](
		"JobPlanSummary",
		apidesc.Named[bindingBody]("JobPlanBinding"),
		apidesc.Named[planCounts]("JobPlanCounts"),
		apidesc.Named[planNotListed]("JobPlanNotListed"),
		apidesc.Named[planChangeResponse]("JobPlanChange"),
		apidesc.Named[planValueChangeResponse]("JobPlanValueChange"),
		apidesc.Named[planValueResponse]("JobPlanValue"),
		apidesc.Declare[json.RawMessage](map[string]any{"description": "Any JSON value."}),
	)
}

// jobDeclarations name the types inside the document of a job.
//
//nolint:gochecknoglobals // A fixed value; Go has no constant slices.
var jobDeclarations = []apidesc.Declaration{
	apidesc.Named[unitResponse]("JobUnit"),
	apidesc.Named[locationResponse]("JobLocation"),
	apidesc.Named[stepResponse]("JobStep"),
	apidesc.Named[phaseResponse]("JobPhase"),
	apidesc.Named[refusalResponse]("JobRefusal"),
	apidesc.Named[stepRecordResponse]("JobStepRecord"),
	apidesc.Named[phaseAttemptResponse]("JobPhaseAttempt"),
	apidesc.Named[logRef]("JobLog"),
	apidesc.Named[runAsResponse]("JobRunAs"),
	apidesc.Named[planResponse]("JobPlan"),
	apidesc.Named[planPartResponse]("JobPlanPart"),
	apidesc.Named[gateResponse]("JobGate"),
	apidesc.Named[approvalResponse]("JobApproval"),
	apidesc.Named[breakGlassBody]("JobBreakGlass"),
	apidesc.Named[triggerResponse]("JobTrigger"),
	apidesc.Named[deliveryResponse]("JobDelivery"),
	apidesc.Named[writeBackResponse]("JobWriteBack"),
	apidesc.Named[editFileResponse]("JobEditFile"),
	apidesc.Named[pushResponse]("JobPush"),
	apidesc.Named[cleanupResponse]("JobCleanup"),
	apidesc.Named[closedResponse]("JobClosed"),
	apidesc.Named[restoredResponse]("JobRestored"),
	apidesc.Named[liveJobResponse]("JobRestoredLive"),
	apidesc.Named[tokenLimitResponse]("JobTokenLimit"),
}

// jobSchema is the body that the routes answer with for a job.
//
//nolint:gochecknoglobals // A fixed value; Go has no constant structs.
var jobSchema = apidesc.Typed[jobResponse]("Job", jobDeclarations...)

// jobListSchema is the body of the job list.
//
//nolint:gochecknoglobals // A fixed value; Go has no constant structs.
var jobListSchema = apidesc.Typed[listJobsResponse](
	"ListJobsResponse", append([]apidesc.Declaration{
		apidesc.Named[jobResponse]("Job"), apidesc.Named[damagedJobsResponse]("DamagedJobs"),
		apidesc.Named[damagedJobResponse]("DamagedJob"),
	}, jobDeclarations...)...,
)

// Operations returns the routes of this adapter that the description of the
// tool-neutral REST API holds: the routes under apidesc.Prefix.
func (h *Handler) Operations() []apidesc.Operation {
	rows := make([]apidesc.Row, 0, len(h.routes))

	for i := range h.routes {
		route := &h.routes[i]

		// The wrapper reads the namespace of the path before the reads on
		// the unit, for each route that is not public.
		var namespaceActions []string

		actions := make([]string, 0, len(route.Reads)+len(route.Actions)+len(route.Filters)+len(route.Writes)+1)

		if route.Scope != ScopePublic {
			namespaceActions = []string{string(identity.ActionNamespaceRead)}
			actions = append(actions, namespaceActions...)
		}

		for _, action := range slices.Concat(route.Reads, route.Actions, route.Filters, route.Writes) {
			actions = append(actions, string(action))

			// An action of a namespace object, for example namespace:break-freeze,
			// has the namespace of the path as its object.
			if strings.HasPrefix(string(action), "namespace:") {
				namespaceActions = append(namespaceActions, string(action))
			}
		}

		rows = append(rows, apidesc.Row{
			Method:           route.Method,
			Path:             route.Path,
			Actions:          actions,
			NamespaceActions: namespaceActions,
			Public:           route.Scope == ScopePublic,
			IdempotencyKey:   route.IdempotencyKey,
		})
	}

	return apidesc.Collect(rows, operationLabels)
}
