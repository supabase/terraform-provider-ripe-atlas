package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	atlasapi "github.com/supabase/atlasctl/pkg/atlasapi"
	"github.com/supabase/atlasctl/pkg/config"
	"github.com/supabase/atlasctl/pkg/plan"
	"github.com/supabase/atlasctl/pkg/selection"
	"github.com/supabase/atlasctl/pkg/snapshot"
)

var (
	_ resource.Resource               = &measurementResource{}
	_ resource.ResourceWithModifyPlan = &measurementResource{}
)

type measurementResource struct {
	clients *providerClients
}

func NewMeasurementResource() resource.Resource {
	return &measurementResource{}
}

func (r *measurementResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_measurement"
}

func (r *measurementResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a RIPE Atlas measurement. Each cohort block creates one RIPE Atlas measurement ID from a distinct, non-overlapping slice of the probe pool. Cohorts are selected in declaration order: each successive cohort draws from the probes not already claimed by earlier ones.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"target": schema.StringAttribute{
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"msm_type": schema.StringAttribute{
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"af": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(4),
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.RequiresReplace(),
				},
			},
			"http_method": schema.StringAttribute{
				Optional:    true,
				Description: "HTTP method: GET, HEAD (default), or POST. Only valid for http measurements.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"http_path": schema.StringAttribute{
				Optional:    true,
				Description: "URL path for HTTP measurements (default \"/\").",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"http_port": schema.Int64Attribute{
				Optional:    true,
				Description: "TCP port for HTTP measurements (default 80).",
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.RequiresReplace(),
				},
			},
			"http_version": schema.StringAttribute{
				Optional:    true,
				Description: "HTTP version: \"1.0\" or \"1.1\". Only valid for http measurements.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"total_hourly_credits": schema.Int64Attribute{
				Computed:    true,
				Description: "Projected RIPE Atlas credit burn per hour, summed across all cohorts.",
			},
			"total_daily_credits": schema.Int64Attribute{
				Computed:    true,
				Description: "Projected RIPE Atlas credit burn per day, summed across all cohorts.",
			},
			"cohorts": schema.ListNestedAttribute{
				Required:    true,
				Description: "Ordered list of cohorts. Each creates one RIPE Atlas measurement. Selection runs in order; each cohort draws from the remaining probe pool after prior cohorts have claimed their probes.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							Required: true,
							PlanModifiers: []planmodifier.String{
								stringplanmodifier.RequiresReplace(),
							},
						},
						"description": schema.StringAttribute{
							Optional:    true,
							Computed:    true,
							Default:     stringdefault.StaticString(""),
							Description: "Free-form description for this cohort, carried through to the measurement output unchanged. Defaults to an empty string.",
						},
						"probe_count": schema.Int64Attribute{
							Required: true,
						},
						"max_probes_per_cell": schema.Int64Attribute{
							Required: true,
						},
						"interval_seconds": schema.Int64Attribute{
							Required: true,
							PlanModifiers: []planmodifier.Int64{
								int64planmodifier.RequiresReplace(),
							},
						},
						"include_probe_ids": schema.SetAttribute{
							Optional:    true,
							ElementType: types.Int64Type,
						},
						"exclude_probe_ids": schema.SetAttribute{
							Optional:    true,
							ElementType: types.Int64Type,
						},
						"cfg": schema.SingleNestedAttribute{
							Optional: true,
							Attributes: map[string]schema.Attribute{
								"exclude_tags": schema.ListAttribute{
									Optional:    true,
									ElementType: types.StringType,
									Description: "Probe tags that hard-exclude a probe from this cohort.",
								},
								"h3_resolution": schema.Int64Attribute{
									Optional:    true,
									Description: "H3 cell resolution for geographic diversity (1–15, default 3).",
								},
								"asn": schema.MapAttribute{
									Optional:    true,
									ElementType: types.Int64Type,
								},
								"tags": schema.MapAttribute{
									Optional:    true,
									ElementType: types.Int64Type,
								},
								"countries": schema.MapAttribute{
									Optional:    true,
									ElementType: types.Int64Type,
								},
								"stability": schema.MapAttribute{
									Optional:    true,
									ElementType: types.Int64Type,
								},
								"cities": schema.ListNestedAttribute{
									Optional:    true,
									Description: "City clusters with scoring bonuses and H3 cell density coefficients for probes within their radius.",
									NestedObject: schema.NestedAttributeObject{
										Attributes: map[string]schema.Attribute{
											"name": schema.StringAttribute{
												Required:    true,
												Description: "Human-readable city name.",
											},
											"lat": schema.Float64Attribute{
												Required:    true,
												Description: "City center latitude.",
											},
											"lon": schema.Float64Attribute{
												Required:    true,
												Description: "City center longitude.",
											},
											"radius_km": schema.Float64Attribute{
												Required:    true,
												Description: "Radius in kilometers within which probes are considered part of this city.",
											},
											"density_coefficient": schema.Float64Attribute{
												Required:    true,
												Description: "H3 cell capacity multiplier for probes within this city. Values > 1 relax the per-cell limit; values < 1 tighten it.",
											},
											"score": schema.Int64Attribute{
												Optional:    true,
												Description: "Additive scoring bonus for probes within radius_km. 0 means no bonus.",
											},
										},
									},
								},
								"disable_continental_shuffle": schema.BoolAttribute{
									Optional:    true,
									Description: "Disable round-robin continental zone interleaving within band tiers. Default false (shuffle enabled).",
								},
							},
						},
						"msm_id": schema.Int64Attribute{
							Computed:    true,
							Description: "RIPE Atlas measurement ID assigned to this cohort.",
						},
						"probe_ids": schema.SetAttribute{
							Computed:    true,
							ElementType: types.Int64Type,
							Description: "Probe IDs selected for this cohort.",
						},
						"hourly_credits": schema.Int64Attribute{
							Computed:    true,
							Description: "Projected RIPE Atlas credit burn per hour for this cohort.",
						},
						"daily_credits": schema.Int64Attribute{
							Computed:    true,
							Description: "Projected RIPE Atlas credit burn per day for this cohort.",
						},
					},
				},
			},
		},
	}
	for name, attr := range optionAttributes() {
		resp.Schema.Attributes[name] = attr
	}
}

type cfgModel struct {
	ExcludeTags               types.List  `tfsdk:"exclude_tags"`
	H3Resolution              types.Int64 `tfsdk:"h3_resolution"`
	ASN                       types.Map   `tfsdk:"asn"`
	Tags                      types.Map   `tfsdk:"tags"`
	Countries                 types.Map   `tfsdk:"countries"`
	Stability                 types.Map   `tfsdk:"stability"`
	Cities                    types.List  `tfsdk:"cities"`
	DisableContinentalShuffle types.Bool  `tfsdk:"disable_continental_shuffle"`
}

type cohortModel struct {
	Name             types.String `tfsdk:"name"`
	Description      types.String `tfsdk:"description"`
	ProbeCount       types.Int64  `tfsdk:"probe_count"`
	MaxProbesPerCell types.Int64  `tfsdk:"max_probes_per_cell"`
	IntervalSeconds  types.Int64  `tfsdk:"interval_seconds"`
	IncludeProbeIDs  types.Set    `tfsdk:"include_probe_ids"`
	ExcludeProbeIDs  types.Set    `tfsdk:"exclude_probe_ids"`
	Cfg              *cfgModel    `tfsdk:"cfg"`
	MsmID            types.Int64  `tfsdk:"msm_id"`
	ProbeIDs         types.Set    `tfsdk:"probe_ids"`
	HourlyCredits    types.Int64  `tfsdk:"hourly_credits"`
	DailyCredits     types.Int64  `tfsdk:"daily_credits"`
}

type measurementModel struct {
	Name               types.String            `tfsdk:"name"`
	Target             types.String            `tfsdk:"target"`
	MsmType            types.String            `tfsdk:"msm_type"`
	AF                 types.Int64             `tfsdk:"af"`
	HttpMethod         types.String            `tfsdk:"http_method"`
	HttpPath           types.String            `tfsdk:"http_path"`
	HttpPort           types.Int64             `tfsdk:"http_port"`
	HttpVersion        types.String            `tfsdk:"http_version"`
	Common             *commonOptionsModel     `tfsdk:"common"`
	Ping               *pingOptionsModel       `tfsdk:"ping"`
	Traceroute         *tracerouteOptionsModel `tfsdk:"traceroute"`
	DNS                *dnsOptionsModel        `tfsdk:"dns"`
	TLS                *tlsOptionsModel        `tfsdk:"tls"`
	HTTP               *httpOptionsModel       `tfsdk:"http"`
	Cohorts            []cohortModel           `tfsdk:"cohorts"`
	TotalHourlyCredits types.Int64             `tfsdk:"total_hourly_credits"`
	TotalDailyCredits  types.Int64             `tfsdk:"total_daily_credits"`
}

func (r *measurementResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	clients, ok := req.ProviderData.(*providerClients)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data type", "Expected *providerClients")
		return
	}
	r.clients = clients
}

// ModifyPlan validates config, preserves msm_id for existing cohorts, and runs
// probe selection at plan time so probe_ids is known before apply.
func (r *measurementResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy plan
	}

	var planData measurementModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &planData)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if len(planData.Cohorts) == 0 {
		resp.Diagnostics.AddError("Missing cohorts", "At least one cohort block is required.")
		return
	}

	resp.Diagnostics.Append(validateMeasurement(planData)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Preserve msm_id for cohorts that already exist in state, matched by name.
	if !req.State.Raw.IsNull() {
		var stateData measurementModel
		if diags := req.State.Get(ctx, &stateData); !diags.HasError() {
			stateByName := make(map[string]cohortModel, len(stateData.Cohorts))
			for _, c := range stateData.Cohorts {
				stateByName[c.Name.ValueString()] = c
			}
			for i, c := range planData.Cohorts {
				if sc, ok := stateByName[c.Name.ValueString()]; ok {
					planData.Cohorts[i].MsmID = sc.MsmID
				}
			}
		}
	}

	// Prefer the provider-configured source; fall back to env vars when Configure
	// has not yet run (e.g. Pulumi bridge preview lifecycle).
	src := probeSourceFromEnv(os.Getenv("RIPE_ATLAS_DEBUG") != "")
	if r.clients != nil {
		src = r.clients.probeSource
	}

	selected, err := runSelection(ctx, src, planData)
	if err != nil {
		// Best-effort: leave probe_ids unknown if selection cannot run at plan time.
		resp.Diagnostics.Append(resp.Plan.Set(ctx, &planData)...)
		return
	}

	// Build a minimal config so DesiredState can populate HourlyCredits/DailyCredits on each spec.
	msmCohorts := make([]config.MeasurementCohort, len(planData.Cohorts))
	for i, c := range planData.Cohorts {
		msmCohorts[i] = buildMeasurementCohort(c)
	}
	cfg := config.Config{
		Measurements: []config.Measurement{{
			Name:        planData.Name.ValueString(),
			Type:        config.MeasurementType(planData.MsmType.ValueString()),
			Target:      planData.Target.ValueString(),
			AF:          int(planData.AF.ValueInt64()),
			HttpMethod:  planData.HttpMethod.ValueString(),
			HttpPath:    planData.HttpPath.ValueString(),
			HttpPort:    uint(planData.HttpPort.ValueInt64()),
			HttpVersion: planData.HttpVersion.ValueString(),
			MsmOptions:  buildMsmOptions(planData),
			Cohorts:     msmCohorts,
		}},
	}
	specs := plan.DesiredState(cfg, map[string][]selection.SelectedCohort{
		planData.Name.ValueString(): selected,
	})

	for i, sc := range selected {
		key := plan.MsmKey{Name: planData.Name.ValueString(), Cohort: planData.Cohorts[i].Name.ValueString()}
		spec := specs[key]
		if err := atlasapi.ValidateMsmSpec(spec); err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Invalid measurement spec for cohort %q", planData.Cohorts[i].Name.ValueString()),
				err.Error(),
			)
			return
		}
		planData.Cohorts[i].ProbeIDs = probeIDsToSet(cohortProbeIDs(sc))
		planData.Cohorts[i].HourlyCredits = types.Int64Value(spec.HourlyCredits)
		planData.Cohorts[i].DailyCredits = types.Int64Value(spec.DailyCredits)
	}

	var totalHourly, totalDaily int64
	for _, c := range planData.Cohorts {
		totalHourly += c.HourlyCredits.ValueInt64()
		totalDaily += c.DailyCredits.ValueInt64()
	}
	planData.TotalHourlyCredits = types.Int64Value(totalHourly)
	planData.TotalDailyCredits = types.Int64Value(totalDaily)

	coverage := selection.Report(selected)
	resp.Diagnostics.AddWarning(
		fmt.Sprintf("Probe selection: %s", planData.Name.ValueString()),
		formatSelectionSummary(specs, coverage),
	)

	resp.Diagnostics.Append(resp.Plan.Set(ctx, &planData)...)
}

func (r *measurementResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var state measurementModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	selected, err := runSelection(ctx, r.clients.probeSource, state)
	if err != nil {
		resp.Diagnostics.AddError("Failed to select probes", err.Error())
		return
	}

	for i, sc := range selected {
		ids := cohortProbeIDs(sc)
		spec := plan.MsmSpec{
			Key:      plan.MsmKey{Name: state.Name.ValueString(), Cohort: state.Cohorts[i].Name.ValueString()},
			Target:   state.Target.ValueString(),
			Type:     plan.MsmType(state.MsmType.ValueString()),
			AF:       int(state.AF.ValueInt64()),
			Interval: int(state.Cohorts[i].IntervalSeconds.ValueInt64()),
			ProbeIDs: ids,

			HttpMethod:  state.HttpMethod.ValueString(),
			HttpPath:    state.HttpPath.ValueString(),
			HttpPort:    uint(state.HttpPort.ValueInt64()),
			HttpVersion: state.HttpVersion.ValueString(),
			Options:     buildMsmOptions(state),
		}

		msmID, err := r.clients.apply.CreateMeasurement(ctx, spec)
		if err != nil {
			// Save partial state so Terraform knows about measurements already created.
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
			resp.Diagnostics.AddError(
				fmt.Sprintf("Failed to create measurement for cohort %q", state.Cohorts[i].Name.ValueString()),
				err.Error(),
			)
			return
		}

		state.Cohorts[i].MsmID = types.Int64Value(int64(msmID))
		state.Cohorts[i].ProbeIDs = probeIDsToSet(ids)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *measurementResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state measurementModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	for i, cohort := range state.Cohorts {
		info, err := r.clients.msm.GetMeasurement(ctx, uint64(cohort.MsmID.ValueInt64()))
		if err != nil {
			if errors.Is(err, plan.ErrMsmNotFound) {
				resp.State.RemoveResource(ctx)
				return
			}
			resp.Diagnostics.AddError(
				fmt.Sprintf("Failed to read measurement for cohort %q", cohort.Name.ValueString()),
				err.Error(),
			)
			return
		}
		state.Cohorts[i].ProbeIDs = probeIDsToSet(info.ProbeIDs)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *measurementResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var stateData, planData measurementModel
	resp.Diagnostics.Append(req.State.Get(ctx, &stateData)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &planData)...)
	if resp.Diagnostics.HasError() {
		return
	}

	selected, err := runSelection(ctx, r.clients.probeSource, planData)
	if err != nil {
		resp.Diagnostics.AddError("Failed to select probes", err.Error())
		return
	}

	// Index state cohorts by name for O(1) lookup.
	stateByName := make(map[string]cohortModel, len(stateData.Cohorts))
	for _, c := range stateData.Cohorts {
		stateByName[c.Name.ValueString()] = c
	}

	for i, sc := range selected {
		ids := cohortProbeIDs(sc)
		cohortName := planData.Cohorts[i].Name.ValueString()

		if stateCohort, exists := stateByName[cohortName]; exists {
			// Existing cohort: diff probe_ids and update participants.
			msmID := uint64(stateCohort.MsmID.ValueInt64())

			// A measurement in a terminal status (stopped, archived, ...)
			// cannot be mutated: the API answers 410 Gone to participation
			// requests. Recreate it instead. No stop is needed since it is
			// already dead; the new ID overwrites the old one in state.
			info, err := r.clients.msm.GetMeasurement(ctx, msmID)
			if err != nil && !errors.Is(err, plan.ErrMsmNotFound) {
				resp.Diagnostics.AddError(
					fmt.Sprintf("Failed to read measurement for cohort %q", cohortName),
					err.Error(),
				)
				return
			}
			if errors.Is(err, plan.ErrMsmNotFound) || plan.IsTerminalMsmStatus(info.StatusID) {
				newID, err := r.clients.apply.CreateMeasurement(ctx, buildCohortSpec(planData, i, ids))
				if err != nil {
					resp.Diagnostics.AddError(
						fmt.Sprintf("Failed to recreate terminal measurement for cohort %q", cohortName),
						err.Error(),
					)
					return
				}
				planData.Cohorts[i].MsmID = types.Int64Value(int64(newID))
				planData.Cohorts[i].ProbeIDs = probeIDsToSet(ids)
				delete(stateByName, cohortName)
				continue
			}

			oldIDs := make(map[uint32]struct{}, len(stateCohort.ProbeIDs.Elements()))
			for _, e := range stateCohort.ProbeIDs.Elements() {
				oldIDs[uint32(e.(types.Int64).ValueInt64())] = struct{}{}
			}
			newIDs := make(map[uint32]struct{}, len(ids))
			for _, id := range ids {
				newIDs[id] = struct{}{}
			}

			var added, removed []uint32
			for id := range newIDs {
				if _, ok := oldIDs[id]; !ok {
					added = append(added, id)
				}
			}
			for id := range oldIDs {
				if _, ok := newIDs[id]; !ok {
					removed = append(removed, id)
				}
			}

			if len(added) > 0 {
				if err := r.clients.apply.AddParticipants(ctx, msmID, added); err != nil {
					resp.Diagnostics.AddError(
						fmt.Sprintf("Failed to add participants to cohort %q", cohortName),
						err.Error(),
					)
					return
				}
			}
			if len(removed) > 0 {
				if err := r.clients.apply.RemoveParticipants(ctx, msmID, removed); err != nil {
					resp.Diagnostics.AddError(
						fmt.Sprintf("Failed to remove participants from cohort %q", cohortName),
						err.Error(),
					)
					return
				}
			}

			planData.Cohorts[i].MsmID = stateCohort.MsmID
			delete(stateByName, cohortName)
		} else {
			// New cohort: create measurement.
			spec := buildCohortSpec(planData, i, ids)
			msmID, err := r.clients.apply.CreateMeasurement(ctx, spec)
			if err != nil {
				resp.Diagnostics.AddError(
					fmt.Sprintf("Failed to create measurement for new cohort %q", cohortName),
					err.Error(),
				)
				return
			}
			planData.Cohorts[i].MsmID = types.Int64Value(int64(msmID))
		}

		planData.Cohorts[i].ProbeIDs = probeIDsToSet(ids)
	}

	// Stop measurements for cohorts removed from the plan.
	for _, removed := range stateByName {
		if err := r.clients.apply.StopMeasurement(ctx, uint64(removed.MsmID.ValueInt64())); err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Failed to stop measurement for removed cohort %q", removed.Name.ValueString()),
				err.Error(),
			)
			return
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &planData)...)
}

func (r *measurementResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state measurementModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	for _, cohort := range state.Cohorts {
		if err := r.clients.apply.StopMeasurement(ctx, uint64(cohort.MsmID.ValueInt64())); err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Failed to stop measurement for cohort %q", cohort.Name.ValueString()),
				err.Error(),
			)
		}
	}
}

var validMsmTypes = map[string]bool{
	"dns": true, "ping": true, "tls": true, "traceroute": true, "http": true,
}

var (
	validHttpMethods  = map[string]bool{"GET": true, "HEAD": true, "POST": true}
	validHttpVersions = map[string]bool{"1.0": true, "1.1": true}
)

// buildCohortSpec builds the MsmSpec for cohort i of the planned measurement.
func buildCohortSpec(m measurementModel, i int, probeIDs []uint32) plan.MsmSpec {
	return plan.MsmSpec{
		Key:      plan.MsmKey{Name: m.Name.ValueString(), Cohort: m.Cohorts[i].Name.ValueString()},
		Target:   m.Target.ValueString(),
		Type:     plan.MsmType(m.MsmType.ValueString()),
		AF:       int(m.AF.ValueInt64()),
		Interval: int(m.Cohorts[i].IntervalSeconds.ValueInt64()),
		ProbeIDs: probeIDs,

		HttpMethod:  m.HttpMethod.ValueString(),
		HttpPath:    m.HttpPath.ValueString(),
		HttpPort:    uint(m.HttpPort.ValueInt64()),
		HttpVersion: m.HttpVersion.ValueString(),
		Options:     buildMsmOptions(m),
	}
}

func validateMeasurement(m measurementModel) diag.Diagnostics {
	var diags diag.Diagnostics

	if !validMsmTypes[m.MsmType.ValueString()] {
		diags.AddAttributeError(
			path.Root("msm_type"),
			"Invalid msm_type",
			fmt.Sprintf("msm_type must be one of: dns, ping, tls, traceroute, http. Got %q.", m.MsmType.ValueString()),
		)
	}

	if m.MsmType.ValueString() == "http" {
		if v := m.HttpMethod.ValueString(); v != "" && !validHttpMethods[v] {
			diags.AddAttributeError(path.Root("http_method"), "Invalid http_method",
				fmt.Sprintf("http_method must be GET, HEAD, or POST. Got %q.", v))
		}
		if v := m.HttpVersion.ValueString(); v != "" && !validHttpVersions[v] {
			diags.AddAttributeError(path.Root("http_version"), "Invalid http_version",
				fmt.Sprintf("http_version must be \"1.0\" or \"1.1\". Got %q.", v))
		}
	} else {
		for _, f := range []struct {
			name string
			set  bool
		}{
			{"http_method", !m.HttpMethod.IsNull() && !m.HttpMethod.IsUnknown()},
			{"http_path", !m.HttpPath.IsNull() && !m.HttpPath.IsUnknown()},
			{"http_port", !m.HttpPort.IsNull() && !m.HttpPort.IsUnknown()},
			{"http_version", !m.HttpVersion.IsNull() && !m.HttpVersion.IsUnknown()},
		} {
			if f.set {
				diags.AddAttributeError(path.Root(f.name), fmt.Sprintf("%s requires http type", f.name),
					fmt.Sprintf("%s is only valid when msm_type is \"http\".", f.name))
			}
		}
	}

	diags.Append(validateOptions(m)...)

	af := m.AF.ValueInt64()
	if af != 4 && af != 6 {
		diags.AddAttributeError(
			path.Root("af"),
			"Invalid af",
			fmt.Sprintf("af must be 4 or 6. Got %d.", af),
		)
	}

	if m.Target.ValueString() == "" {
		diags.AddAttributeError(
			path.Root("target"),
			"Empty target",
			"target must not be empty.",
		)
	}

	for i, c := range m.Cohorts {
		if c.IntervalSeconds.ValueInt64() < 60 {
			diags.AddAttributeError(
				path.Root("cohorts").AtListIndex(i).AtName("interval_seconds"),
				"Invalid interval_seconds",
				fmt.Sprintf("interval_seconds must be at least 60. Got %d.", c.IntervalSeconds.ValueInt64()),
			)
		}
		if c.ProbeCount.ValueInt64() <= 0 {
			diags.AddAttributeError(
				path.Root("cohorts").AtListIndex(i).AtName("probe_count"),
				"Invalid probe_count",
				fmt.Sprintf("probe_count must be positive. Got %d.", c.ProbeCount.ValueInt64()),
			)
		}
		if c.MaxProbesPerCell.ValueInt64() <= 0 {
			diags.AddAttributeError(
				path.Root("cohorts").AtListIndex(i).AtName("max_probes_per_cell"),
				"Invalid max_probes_per_cell",
				fmt.Sprintf("max_probes_per_cell must be positive. Got %d.", c.MaxProbesPerCell.ValueInt64()),
			)
		}
	}

	return diags
}

// runSelection fetches probes from src and runs probe selection for all cohorts
// together so drawdown is applied correctly. Per-cohort exclude_tags filtering
// is handled inside selection.Select via cohort.Cfg.ExcludeTags.
func runSelection(ctx context.Context, src snapshot.ProbeSource, m measurementModel) ([]selection.SelectedCohort, error) {
	rawProbes, err := src.Probes(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading probes: %w", err)
	}

	probes := selection.NewProbes(len(rawProbes))
	for _, p := range rawProbes {
		probes.Append(p)
	}
	probes.Close()

	cohorts := make([]config.MeasurementCohort, len(m.Cohorts))
	for i, c := range m.Cohorts {
		cohorts[i] = buildMeasurementCohort(c)
	}

	orderer := selection.NewDefaultOrderer()
	selected, err := selection.Select(ctx, probes, cohorts, orderer)
	if err != nil {
		return nil, fmt.Errorf("selecting probes: %w", err)
	}
	if len(selected) != len(cohorts) {
		return nil, fmt.Errorf("selection returned %d cohorts, expected %d", len(selected), len(cohorts))
	}
	return selected, nil
}

func cohortProbeIDs(sc selection.SelectedCohort) []uint32 {
	ids := make([]uint32, len(sc.Probes))
	for i, p := range sc.Probes {
		ids[i] = p.ID
	}
	return ids
}

func buildMeasurementCohort(c cohortModel) config.MeasurementCohort {
	cohort := config.MeasurementCohort{
		Name:             c.Name.ValueString(),
		ProbeCount:       int(c.ProbeCount.ValueInt64()),
		MaxProbesPerCell: int(c.MaxProbesPerCell.ValueInt64()),
		IntervalSeconds:  int(c.IntervalSeconds.ValueInt64()),
	}

	if !c.IncludeProbeIDs.IsNull() && !c.IncludeProbeIDs.IsUnknown() {
		for _, v := range c.IncludeProbeIDs.Elements() {
			cohort.IncludeProbeIDs = append(cohort.IncludeProbeIDs, uint32(v.(types.Int64).ValueInt64()))
		}
	}

	if !c.ExcludeProbeIDs.IsNull() && !c.ExcludeProbeIDs.IsUnknown() {
		for _, v := range c.ExcludeProbeIDs.Elements() {
			cohort.ExcludeProbeIDs = append(cohort.ExcludeProbeIDs, uint32(v.(types.Int64).ValueInt64()))
		}
	}

	if c.Cfg != nil {
		cohort.Cfg = buildCohortCfg(*c.Cfg)
	}

	return cohort
}

func buildCohortCfg(c cfgModel) config.CohortCfg {
	var cfg config.CohortCfg

	if !c.ExcludeTags.IsNull() && !c.ExcludeTags.IsUnknown() {
		for _, v := range c.ExcludeTags.Elements() {
			cfg.ExcludeTags = append(cfg.ExcludeTags, v.(types.String).ValueString())
		}
	}

	if !c.H3Resolution.IsNull() && !c.H3Resolution.IsUnknown() {
		cfg.H3Resolution = int(c.H3Resolution.ValueInt64())
	}

	if !c.ASN.IsNull() && !c.ASN.IsUnknown() {
		cfg.ASN = make(map[uint32]int, len(c.ASN.Elements()))
		for k, v := range c.ASN.Elements() {
			n, _ := strconv.ParseUint(k, 10, 32)
			cfg.ASN[uint32(n)] = int(v.(types.Int64).ValueInt64())
		}
	}

	if !c.Tags.IsNull() && !c.Tags.IsUnknown() {
		cfg.Tags = make(map[string]int, len(c.Tags.Elements()))
		for k, v := range c.Tags.Elements() {
			cfg.Tags[k] = int(v.(types.Int64).ValueInt64())
		}
	}

	if !c.Countries.IsNull() && !c.Countries.IsUnknown() {
		cfg.Countries = make(map[string]int, len(c.Countries.Elements()))
		for k, v := range c.Countries.Elements() {
			cfg.Countries[k] = int(v.(types.Int64).ValueInt64())
		}
	}

	if !c.Stability.IsNull() && !c.Stability.IsUnknown() {
		cfg.Stability = make(map[string]int, len(c.Stability.Elements()))
		for k, v := range c.Stability.Elements() {
			cfg.Stability[k] = int(v.(types.Int64).ValueInt64())
		}
	}

	if !c.Cities.IsNull() && !c.Cities.IsUnknown() {
		for _, elem := range c.Cities.Elements() {
			obj := elem.(types.Object)
			attrs := obj.Attributes()
			city := config.CityConfig{
				Name:               attrs["name"].(types.String).ValueString(),
				Lat:                attrs["lat"].(types.Float64).ValueFloat64(),
				Lon:                attrs["lon"].(types.Float64).ValueFloat64(),
				RadiusKm:           attrs["radius_km"].(types.Float64).ValueFloat64(),
				DensityCoefficient: attrs["density_coefficient"].(types.Float64).ValueFloat64(),
			}
			if s := attrs["score"]; s != nil && !s.(types.Int64).IsNull() && !s.(types.Int64).IsUnknown() {
				city.Score = int(s.(types.Int64).ValueInt64())
			}
			cfg.Cities = append(cfg.Cities, city)
		}
	}

	if !c.DisableContinentalShuffle.IsNull() && !c.DisableContinentalShuffle.IsUnknown() {
		cfg.DisableContinentalShuffle = c.DisableContinentalShuffle.ValueBool()
	}

	return cfg
}

func probeIDsToSet(ids []uint32) types.Set {
	elems := make([]attr.Value, len(ids))
	for i, id := range ids {
		elems[i] = types.Int64Value(int64(id))
	}
	return types.SetValueMust(types.Int64Type, elems)
}

// formatSelectionSummary combines per-cohort specs and a coverage report into
// a single human-readable string for use as a planning diagnostic warning.
func formatSelectionSummary(specs map[plan.MsmKey]plan.MsmSpec, cov selection.CoverageReport) string {
	var b strings.Builder

	var totalDaily, totalHourly int64
	// Sort keys for deterministic output.
	keys := make([]plan.MsmKey, 0, len(specs))
	for k := range specs {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && specs[keys[j]].DailyCredits > specs[keys[j-1]].DailyCredits; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	for _, k := range keys {
		s := specs[k]
		totalHourly += s.HourlyCredits
		totalDaily += s.DailyCredits
		fmt.Fprintf(&b, "  %s/%s (%s, %d probes, %ds): %s/day\n",
			k.Name, k.Cohort, s.Type, len(s.ProbeIDs), s.Interval, formatInt(s.DailyCredits))
	}
	fmt.Fprintf(&b, "Credits: %s/hour  %s/day  %s/week\n", formatInt(totalHourly), formatInt(totalDaily), formatInt(totalDaily*7))
	fmt.Fprintf(&b, "\n")
	b.WriteString(cov.Format())

	return b.String()
}

// formatInt formats an int64 with thousands separators for readability.
func formatInt(n int64) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	start := len(s) % 3
	if start > 0 {
		b.WriteString(s[:start])
	}
	for i := start; i < len(s); i += 3 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
