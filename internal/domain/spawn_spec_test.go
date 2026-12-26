package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
)

func sampleLeasingMarkdown(spawnLine string) string {
	return strings.Join([]string{
		"# 签约跟进过程",
		"[[process_meta:proc:leasing|签约跟进]]",
		"[[role:customer->type:person|客户]]",
		"[[role:property->type:unit|房源]]",
		"[[state:pending_viewing*initial|待带看]]",
		"[[state:viewed|已带看]]",
		"[[state:signed*terminal|已签约]]",
		"[[transition:complete_viewing(pending_viewing->viewed)@on:type:property_viewing#match:customer,property|完成带看]]",
		"[[transition:sign_lease(viewed->signed)@on:type:lease_signed#match:customer,property|完成签约]]",
		spawnLine,
	}, "\n")
}

func sampleLeasingSpawnOptions() collab.SpawnPokaYokeOptions {
	return collab.SpawnPokaYokeOptions{
		DefinitionSpace: "/sales/leasing",
		ProcessRoles: []domain.RoleSpec{
			{Name: "customer", TargetType: "type:person", Required: true},
			{Name: "property", TargetType: "type:unit", Required: true},
		},
		EventTypeRoles: map[string][]domain.RoleSpec{
			"type:property_viewing": {
				{Name: "customer", TargetType: "type:person", Required: true},
				{Name: "property", TargetType: "type:unit", Required: true},
				{Name: "agent", TargetType: "type:person"},
			},
		},
		GuardRules: map[string]domain.SpawnGuardRule{
			"eligible_leasing_start": {
				Predicate: "eligible_leasing_start",
				Signature: &domain.PredicateSignature{
					Predicate: "eligible_leasing_start",
					Arity:     1,
					ArgTypes:  []string{"type:property_viewing"},
					Roles:     []domain.RoleDef{{Name: "event", EntityKind: "event"}},
				},
				MangleClause: `eligible_leasing_start(E) :- role(E, "customer", C), role(E, "property", P).`,
			},
		},
	}
}

func TestSpawnSpec_ParsesAndValidatesSpawnPrimitiveWithKeyGuardAndInitState(t *testing.T) {
	t.Parallel()

	spawnLine := "[[spawn:leasing_from_viewing@on:type:property_viewing#key:customer,property#guard:eligible_leasing_start#init:pending_viewing|带看触发签约跟进]]"
	md := sampleLeasingMarkdown(spawnLine)

	prims, errs := collab.ParseWikiMarkdown(md, nil)
	if len(errs) != 0 {
		t.Fatalf("ParseWikiMarkdown returned unexpected errors: %+v", errs)
	}

	var spawnPrim *collab.ParsedPrimitive
	for i := range prims {
		if prims[i].Kind == collab.PrimitiveSpawn {
			spawnPrim = &prims[i]
			break
		}
	}
	if spawnPrim == nil {
		t.Fatalf("expected PrimitiveSpawn in parsed primitives, got %d primitives", len(prims))
	}
	if spawnPrim.Line != 10 || spawnPrim.Col != 1 {
		t.Fatalf("spawn position = (%d,%d), want (10,1)", spawnPrim.Line, spawnPrim.Col)
	}

	fields, ok := spawnPrim.SpawnFields()
	if !ok {
		t.Fatalf("SpawnFields() returned ok=false")
	}
	if fields.RuleID != "leasing_from_viewing" {
		t.Errorf("RuleID = %q, want %q", fields.RuleID, "leasing_from_viewing")
	}
	if fields.EventTypeID != "type:property_viewing" {
		t.Errorf("EventTypeID = %q, want %q", fields.EventTypeID, "type:property_viewing")
	}
	if strings.Join(fields.KeyRoles, ",") != "customer,property" {
		t.Errorf("KeyRoles = %v, want [customer property]", fields.KeyRoles)
	}
	if fields.GuardPredicate != "eligible_leasing_start" {
		t.Errorf("GuardPredicate = %q, want %q", fields.GuardPredicate, "eligible_leasing_start")
	}
	if fields.InitStateID != "pending_viewing" {
		t.Errorf("InitStateID = %q, want %q", fields.InitStateID, "pending_viewing")
	}
	if fields.Label != "带看触发签约跟进" {
		t.Errorf("Label = %q, want %q", fields.Label, "带看触发签约跟进")
	}

	result, specs := collab.AnalyzeWikiMarkdownWithSpawn(md, sampleLeasingSpawnOptions())
	if !result.Publishable {
		t.Fatalf("expected Publishable=true, diagnostics: %+v", result.Diagnostics)
	}
	if len(specs) != 1 {
		t.Fatalf("len(specs) = %d, want 1", len(specs))
	}
	spec := specs[0]
	if spec.DefinitionOriginSpace != "/sales/leasing" || spec.InstanceOwnerSpace != "/sales/leasing" {
		t.Fatalf("origin spaces = (%q, %q), want (/sales/leasing, /sales/leasing)", spec.DefinitionOriginSpace, spec.InstanceOwnerSpace)
	}
	origin := spec.Origin()
	if err := origin.ValidateTriggerScope(false); err != nil {
		t.Fatalf("same-space origin should validate: %v", err)
	}

	t.Run("optional_guard_and_init_omitted_succeeds", func(t *testing.T) {
		t.Parallel()
		minimal := sampleLeasingMarkdown("[[spawn:simple_spawn@on:type:property_viewing#key:customer,property|简化建单]]")
		res, outSpecs := collab.AnalyzeWikiMarkdownWithSpawn(minimal, sampleLeasingSpawnOptions())
		if !res.Publishable || len(res.Diagnostics) != 0 {
			t.Fatalf("expected publishable minimal spawn, diagnostics: %+v", res.Diagnostics)
		}
		if len(outSpecs) != 1 || outSpecs[0].GuardPredicate != "" || outSpecs[0].InitStateID != "" {
			t.Fatalf("unexpected minimal spec: %+v", outSpecs)
		}
	})

	t.Run("subtype_event_role_compatible_with_supertype_process_role", func(t *testing.T) {
		t.Parallel()
		hierarchy := domain.NewTypeHierarchy()
		if err := hierarchy.AddSubtypeOf("type:vip_person", "type:person"); err != nil {
			t.Fatalf("AddSubtypeOf: %v", err)
		}
		opts := sampleLeasingSpawnOptions()
		opts.TypeHierarchy = hierarchy
		opts.EventTypeRoles["type:property_viewing"] = []domain.RoleSpec{
			{Name: "customer", TargetType: "type:vip_person", Required: true},
			{Name: "property", TargetType: "type:unit", Required: true},
		}
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, opts)
		if !res.Publishable {
			t.Fatalf("subtype event role should be compatible with supertype process role, got: %+v", res.Diagnostics)
		}
	})
}

func TestSpawnSpec_RejectsMissingKeyOrUnmappedRoleOrInvalidInit(t *testing.T) {
	t.Parallel()

	t.Run("markdown_missing_key_rejected_axis1", func(t *testing.T) {
		t.Parallel()
		md := sampleLeasingMarkdown("[[spawn:no_key@on:type:property_viewing|缺少业务键]]")
		res, specs := collab.AnalyzeWikiMarkdownWithSpawn(md, sampleLeasingSpawnOptions())
		if res.Publishable {
			t.Fatalf("expected Publishable=false for missing #key")
		}
		if len(specs) != 0 {
			t.Fatalf("expected no specs on syntax error, got %d", len(specs))
		}
		if len(res.Diagnostics) == 0 || res.Diagnostics[0].Axis != 1 || res.Diagnostics[0].Position.Line != 10 {
			t.Fatalf("expected Axis 1 diagnostic on line 10, got %+v", res.Diagnostics)
		}
	})

	t.Run("domain_missing_key_rejected", func(t *testing.T) {
		t.Parallel()
		spec := domain.SpawnRuleSpec{
			RuleID:                "no_key",
			EventTypeID:           "type:property_viewing",
			KeyRoles:              nil,
			DefinitionOriginSpace: "/sales/leasing",
			InstanceOwnerSpace:    "/sales/leasing",
		}
		err := domain.ValidateSpawnRule(spec, domain.SpawnValidationContext{
			DefinitionSpace: "/sales/leasing",
			ProcessRoles:    []domain.RoleSpec{{Name: "customer", TargetType: "type:person"}},
			InitialStates:   []string{"pending_viewing"},
		})
		if !errors.Is(err, domain.ErrSpawnMissingKey) {
			t.Fatalf("err = %v, want ErrSpawnMissingKey", err)
		}
	})

	t.Run("undeclared_key_role_rejected_axis2", func(t *testing.T) {
		t.Parallel()
		md := sampleLeasingMarkdown("[[spawn:bad_role@on:type:property_viewing#key:customer,ghost_role|未声明角色]]")
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, sampleLeasingSpawnOptions())
		if res.Publishable {
			t.Fatalf("expected Publishable=false for undeclared #key role")
		}
		assertHasDiagnostic(t, res.Diagnostics, 2, domain.SpawnIssueUndeclaredRole, 10)
	})

	t.Run("unmapped_event_role_rejected_axis2", func(t *testing.T) {
		t.Parallel()
		opts := sampleLeasingSpawnOptions()
		opts.EventTypeRoles["type:property_viewing"] = []domain.RoleSpec{
			{Name: "customer", TargetType: "type:person", Required: true},
		}
		md := sampleLeasingMarkdown("[[spawn:unmapped@on:type:property_viewing#key:customer,property|事件未提供房源]]")
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, opts)
		if res.Publishable {
			t.Fatalf("expected Publishable=false when event type lacks mapped role")
		}
		assertHasDiagnostic(t, res.Diagnostics, 2, domain.SpawnIssueUnmappedRole, 10)
		assertHasDiagnostic(t, res.Diagnostics, 2, domain.SpawnIssueMissingRequiredRole, 10)
	})

	t.Run("incompatible_role_target_type_rejected", func(t *testing.T) {
		t.Parallel()
		opts := sampleLeasingSpawnOptions()
		opts.EventTypeRoles["type:property_viewing"] = []domain.RoleSpec{
			{Name: "customer", TargetType: "type:organization", Required: true},
			{Name: "property", TargetType: "type:unit", Required: true},
		}
		md := sampleLeasingMarkdown("[[spawn:type_mismatch@on:type:property_viewing#key:customer,property|类型不兼容]]")
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, opts)
		if res.Publishable {
			t.Fatalf("expected Publishable=false for incompatible role type")
		}
		assertHasDiagnostic(t, res.Diagnostics, 2, domain.SpawnIssueRoleTypeMismatch, 10)
	})

	t.Run("missing_required_non_key_role_rejected", func(t *testing.T) {
		t.Parallel()
		opts := sampleLeasingSpawnOptions()
		opts.ProcessRoles = append(opts.ProcessRoles, domain.RoleSpec{
			Name:       "branch",
			TargetType: "type:org",
			Required:   true,
		})
		md := sampleLeasingMarkdown("[[spawn:missing_req@on:type:property_viewing#key:customer,property|缺少必填非键角色]]")
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, opts)
		if res.Publishable {
			t.Fatalf("expected Publishable=false when required process role is unmapped from event")
		}
		assertHasDiagnostic(t, res.Diagnostics, 2, domain.SpawnIssueMissingRequiredRole, 10)
	})

	t.Run("invalid_init_state_non_initial_or_undeclared_rejected_axis3", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			init string
		}{
			{name: "non_initial_state", init: "viewed"},
			{name: "terminal_state", init: "signed"},
			{name: "undeclared_state", init: "nonexistent"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				md := sampleLeasingMarkdown("[[spawn:bad_init@on:type:property_viewing#key:customer,property#init:" + tc.init + "|非法初始态]]")
				res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, sampleLeasingSpawnOptions())
				if res.Publishable {
					t.Fatalf("expected Publishable=false for #init:%s", tc.init)
				}
				assertHasDiagnostic(t, res.Diagnostics, 3, domain.SpawnIssueInvalidInitState, 10)
			})
		}
	})
}

func TestSpawnSpec_RejectsSpawnGuardDependingOnNonexistentProcessPartOf(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		guardName string
		guardRule domain.SpawnGuardRule
		wantErr   error
	}{
		{
			name:      "direct_part_of_in_mangle_clause",
			guardName: "circular_part_of",
			guardRule: domain.SpawnGuardRule{
				Predicate:    "circular_part_of",
				MangleClause: `circular_part_of(E) :- part_of(E, P), role(E, "customer", C).`,
			},
			wantErr: domain.ErrSpawnCircularDependency,
		},
		{
			name:      "negated_part_of_in_mangle_clause",
			guardName: "negated_part_of",
			guardRule: domain.SpawnGuardRule{
				Predicate:    "negated_part_of",
				MangleClause: `negated_part_of(E) :- role(E, "customer", C), !part_of(E, P).`,
			},
			wantErr: domain.ErrSpawnCircularDependency,
		},
		{
			name:      "process_state_predicate_in_clause",
			guardName: "depends_on_state",
			guardRule: domain.SpawnGuardRule{
				Predicate:    "depends_on_state",
				MangleClause: `depends_on_state(E) :- role(E, "customer", C), process_state(P, "pending_viewing").`,
			},
			wantErr: domain.ErrSpawnCircularDependency,
		},
		{
			name:      "signature_arg_type_process_instance",
			guardName: "sig_takes_process",
			guardRule: domain.SpawnGuardRule{
				Predicate: "sig_takes_process",
				Signature: &domain.PredicateSignature{
					Predicate: "sig_takes_process",
					Arity:     2,
					ArgTypes:  []string{"type:property_viewing", string(domain.ObjectKindProcessInstance)},
				},
			},
			wantErr: domain.ErrSpawnCircularDependency,
		},
		{
			name:      "signature_role_pending_process",
			guardName: "sig_role_process",
			guardRule: domain.SpawnGuardRule{
				Predicate: "sig_role_process",
				Signature: &domain.PredicateSignature{
					Predicate: "sig_role_process",
					Arity:     2,
					Roles: []domain.RoleDef{
						{Name: "event", EntityKind: "event"},
						{Name: "pending_process", EntityKind: "entity"},
					},
				},
			},
			wantErr: domain.ErrSpawnCircularDependency,
		},
		{
			name:      "unparseable_guard_clause",
			guardName: "broken_mangle",
			guardRule: domain.SpawnGuardRule{
				Predicate:    "broken_mangle",
				MangleClause: `broken_mangle(E) :- (((`,
			},
			wantErr: domain.ErrSpawnInvalidGuard,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := sampleLeasingSpawnOptions()
			opts.GuardRules[tc.guardName] = tc.guardRule
			md := sampleLeasingMarkdown("[[spawn:rule_circ@on:type:property_viewing#key:customer,property#guard:" + tc.guardName + "#init:pending_viewing|循环守卫]]")

			res, specs := collab.AnalyzeWikiMarkdownWithSpawn(md, opts)
			if res.Publishable {
				t.Fatalf("expected Publishable=false for %s", tc.name)
			}
			wantCode := domain.SpawnIssueCircularDependency
			if errors.Is(tc.wantErr, domain.ErrSpawnInvalidGuard) {
				wantCode = domain.SpawnIssueInvalidGuard
			}
			assertHasDiagnostic(t, res.Diagnostics, 4, wantCode, 10)

			err := domain.ValidateSpawnRules(specs, domain.SpawnValidationContext{
				DefinitionSpace: opts.DefinitionSpace,
				ProcessRoles:    opts.ProcessRoles,
				EventTypeRoles:  opts.EventTypeRoles,
				DeclaredStates:  []string{"pending_viewing", "viewed", "signed"},
				InitialStates:   []string{"pending_viewing"},
				GuardRules:      opts.GuardRules,
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateSpawnRules err = %v, want %v", err, tc.wantErr)
			}
		})
	}

	t.Run("direct_part_of_as_guard_predicate_rejected_even_without_catalog", func(t *testing.T) {
		t.Parallel()
		err := domain.ValidateSpawnRule(domain.SpawnRuleSpec{
			RuleID:                "direct_part_of",
			EventTypeID:           "type:property_viewing",
			KeyRoles:              []string{"customer"},
			GuardPredicate:        "part_of",
			DefinitionOriginSpace: "/sales",
			InstanceOwnerSpace:    "/sales",
		}, domain.SpawnValidationContext{
			DefinitionSpace: "/sales",
			ProcessRoles:    []domain.RoleSpec{{Name: "customer"}},
			InitialStates:   []string{"init"},
		})
		if !errors.Is(err, domain.ErrSpawnCircularDependency) {
			t.Fatalf("err = %v, want ErrSpawnCircularDependency", err)
		}
	})

	t.Run("unknown_guard_when_catalog_present_fails_closed", func(t *testing.T) {
		t.Parallel()
		md := sampleLeasingMarkdown("[[spawn:unknown_g@on:type:property_viewing#key:customer,property#guard:no_such_guard|未知守卫]]")
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, sampleLeasingSpawnOptions())
		if res.Publishable {
			t.Fatalf("expected Publishable=false for unknown guard")
		}
		assertHasDiagnostic(t, res.Diagnostics, 4, domain.SpawnIssueInvalidGuard, 10)
	})
}

// TestSpawnSpec_Adversarial covers all 5 mechanical adversarial probes:
// Probe 1 (Sibling entrypoints & concurrency): sibling_entrypoints_concurrent_race_free
// Probe 2 (Key-space/duplicate/collision): duplicate_rule_id_empty_key_and_namespace_collision
// Probe 3 (Independent oracles & lifecycle survival): json_roundtrip_clone_isolation_and_transitive_circular_oracle
// Probe 4 (Fault/scope isolation & context switch): cross_space_scope_policy_and_redaction_isolation
// Probe 5 (Zero-bypass external seam & hostile inputs): external_markdown_seam_code_fence_and_hostile_syntax
func TestSpawnSpec_Adversarial(t *testing.T) {
	t.Parallel()

	t.Run("sibling_entrypoints_concurrent_race_free", func(t *testing.T) {
		t.Parallel()
		md := sampleLeasingMarkdown("[[spawn:leasing_from_viewing@on:type:property_viewing#key:customer,property#guard:eligible_leasing_start#init:pending_viewing|带看触发签约跟进]]") +
			"\n参考主体 [[entity:person:wang|王先生]] 与 [[obs:obs_1|记录]]"
		opts := sampleLeasingSpawnOptions()

		const workers = 8
		var wg sync.WaitGroup
		errCh := make(chan string, workers*4)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				prims, parseErrs := collab.ParseWikiMarkdown(md, nil)
				if len(parseErrs) != 0 {
					errCh <- "ParseWikiMarkdown failed"
					return
				}
				backfilled, err := collab.BackfillWikiMarkdown(md, prims)
				if err != nil || backfilled != md {
					errCh <- "BackfillWikiMarkdown mutated spawn/sibling markdown"
					return
				}
				redacted, _ := collab.RedactWikiMarkdown(md, collab.RedactionContext{EntityID: "proc:leasing"})
				if !strings.Contains(redacted, "[[spawn:leasing_from_viewing@on:") {
					errCh <- "RedactWikiMarkdown corrupted spawn primitive"
					return
				}
				res, specs := collab.AnalyzeWikiMarkdownWithSpawn(md, opts)
				if !res.Publishable || len(specs) != 1 || len(res.StateMachine.Edges) != 2 {
					errCh <- "AnalyzeWikiMarkdownWithSpawn interfered with sibling state machine"
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for msg := range errCh {
			t.Fatal(msg)
		}
	})

	t.Run("duplicate_rule_id_empty_key_and_namespace_collision", func(t *testing.T) {
		t.Parallel()
		// Duplicate rule_id across two [[spawn:...]] declarations in the same process definition.
		dupMD := sampleLeasingMarkdown(
			"[[spawn:dup_rule@on:type:property_viewing#key:customer,property#init:pending_viewing|规则一]]\n" +
				"[[spawn:dup_rule@on:type:property_viewing#key:customer#init:pending_viewing|规则二]]",
		)
		res, specs := collab.AnalyzeWikiMarkdownWithSpawn(dupMD, sampleLeasingSpawnOptions())
		if res.Publishable {
			t.Fatalf("expected Publishable=false for duplicate rule_id")
		}
		if len(specs) != 2 {
			t.Fatalf("expected 2 parsed spawn specs, got %d", len(specs))
		}
		var dupDiag *collab.PokaYokeDiagnostic
		for i := range res.Diagnostics {
			if res.Diagnostics[i].Code == domain.SpawnIssueDuplicateRuleID {
				dupDiag = &res.Diagnostics[i]
				break
			}
		}
		if dupDiag == nil {
			t.Fatalf("expected SPAWN_DUPLICATE_RULE_ID diagnostic, got %+v", res.Diagnostics)
		}
		if dupDiag.Position.Line != 11 || len(dupDiag.Related) != 1 || dupDiag.Related[0].Line != 10 {
			t.Fatalf("duplicate diagnostic line=%d related=%+v, want line=11 related=[line=10]", dupDiag.Position.Line, dupDiag.Related)
		}

		// Empty key segments & duplicate key role in Markdown syntax.
		for _, badKey := range []string{
			"#key:customer,",
			"#key:,property",
			"#key:customer,,property",
			"#key:",
			"#key:customer,customer",
		} {
			badMD := sampleLeasingMarkdown("[[spawn:r1@on:type:property_viewing" + badKey + "|坏键]]")
			prims, parseErrs := collab.ParseWikiMarkdown(badMD, nil)
			if len(parseErrs) == 0 {
				t.Fatalf("expected syntax error for %q, got prims=%+v", badKey, prims)
			}
			if parseErrs[0].Line != 10 {
				t.Fatalf("syntax error line for %q = %d, want 10", badKey, parseErrs[0].Line)
			}
		}

		// Direct domain validation rejects empty key segments too (bypassing parser).
		directErr := domain.ValidateSpawnRule(domain.SpawnRuleSpec{
			RuleID:                "direct_empty_seg",
			EventTypeID:           "type:property_viewing",
			KeyRoles:              []string{"customer", ""},
			DefinitionOriginSpace: "/sales/leasing",
			InstanceOwnerSpace:    "/sales/leasing",
		}, domain.SpawnValidationContext{
			DefinitionSpace: "/sales/leasing",
			ProcessRoles:    []domain.RoleSpec{{Name: "customer"}},
			InitialStates:   []string{"pending_viewing"},
		})
		if !errors.Is(directErr, domain.ErrSpawnEmptyKeySegment) {
			t.Fatalf("direct empty key segment err = %v, want ErrSpawnEmptyKeySegment", directErr)
		}

		// Same raw ID shared across state/transition/spawn namespaces does not collide.
		nsMD := sampleLeasingMarkdown("[[spawn:pending_viewing@on:type:property_viewing#key:customer,property#init:pending_viewing|同名不冲突]]")
		nsRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(nsMD, sampleLeasingSpawnOptions())
		if !nsRes.Publishable {
			t.Fatalf("spawn rule_id matching state id should not collide across namespaces: %+v", nsRes.Diagnostics)
		}
	})

	t.Run("json_roundtrip_clone_isolation_and_transitive_circular_oracle", func(t *testing.T) {
		t.Parallel()
		orig := domain.SpawnRuleSpec{
			RuleID:                "r_json",
			ProcessDefID:          "proc:leasing",
			EventTypeID:           "type:property_viewing",
			KeyRoles:              []string{"customer", "property"},
			GuardPredicate:        "eligible_leasing_start",
			InitStateID:           "pending_viewing",
			Label:                 "JSON 往返",
			DefinitionOriginSpace: "/templates/leasing",
			InstanceOwnerSpace:    "/sales/branch_a",
		}
		cloned := orig.Clone()
		cloned.KeyRoles[0] = "mutated"
		if orig.KeyRoles[0] != "customer" {
			t.Fatalf("Clone() failed to isolate KeyRoles slice")
		}
		raw, err := json.Marshal(orig)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		var decoded domain.SpawnRuleSpec
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if decoded.DefinitionOriginSpace != "/templates/leasing" || decoded.InstanceOwnerSpace != "/sales/branch_a" {
			t.Fatalf("origin fields lost across JSON round-trip: %+v", decoded.Origin())
		}
		if decoded.Origin().IsSameSpace() {
			t.Fatalf("distinct origin spaces reported IsSameSpace=true")
		}

		// Transitive circular dependency: guard_top -> helper_mid -> part_of(E, P), plus cyclic helper_loop -> helper_loop.
		ctx := domain.SpawnValidationContext{
			DefinitionSpace: "/sales/leasing",
			ProcessRoles:    []domain.RoleSpec{{Name: "customer"}, {Name: "property"}},
			InitialStates:   []string{"pending_viewing"},
			GuardRules: map[string]domain.SpawnGuardRule{
				"guard_top": {
					Predicate:    "guard_top",
					MangleClause: `guard_top(E) :- helper_loop(E), helper_mid(E).`,
				},
				"helper_loop": {
					Predicate:    "helper_loop",
					MangleClause: `helper_loop(E) :- helper_loop(E).`,
				},
				"helper_mid": {
					Predicate:    "helper_mid",
					MangleClause: `helper_mid(E) :- part_of(E, P).`,
				},
			},
		}
		transErr := domain.ValidateSpawnRule(domain.SpawnRuleSpec{
			RuleID:                "r_trans",
			EventTypeID:           "type:property_viewing",
			KeyRoles:              []string{"customer", "property"},
			GuardPredicate:        "guard_top",
			InitStateID:           "pending_viewing",
			DefinitionOriginSpace: "/sales/leasing",
			InstanceOwnerSpace:    "/sales/leasing",
		}, ctx)
		if !errors.Is(transErr, domain.ErrSpawnCircularDependency) {
			t.Fatalf("expected transitive circular dependency error, got %v", transErr)
		}
	})

	t.Run("cross_space_scope_policy_and_redaction_isolation", func(t *testing.T) {
		t.Parallel()
		// Parent directory template -> child space must be rejected by default (no implicit recursion).
		parentOrigin := domain.ProcessInstanceOrigin{
			DefinitionOriginSpace: "/sales",
			InstanceOwnerSpace:    "/sales/team_a",
		}
		if err := parentOrigin.ValidateTriggerScope(false); !errors.Is(err, domain.ErrSpawnCrossSpaceDenied) {
			t.Fatalf("parent->child trigger should fail with ErrSpawnCrossSpaceDenied, got %v", err)
		}
		if err := parentOrigin.ValidateTriggerScope(true); err != nil {
			t.Fatalf("explicit cross-space opt-in should succeed, got %v", err)
		}

		// @case overlay is forbidden in ProcessInstanceOrigin.
		if _, err := domain.NewSameSpaceOrigin("/sales@case-1"); !errors.Is(err, domain.ErrInvalidSpacePath) {
			t.Fatalf("case overlay space should fail with ErrInvalidSpacePath, got %v", err)
		}

		// Cross-space via AnalyzeWikiMarkdownWithSpawn defaults to rejected (Axis 4).
		opts := sampleLeasingSpawnOptions()
		opts.DefinitionSpace = "/sales"
		opts.InstanceOwnerSpace = "/sales/team_a"
		md := sampleLeasingMarkdown("[[spawn:cross_pkg@on:type:property_viewing#key:customer,property#init:pending_viewing|跨包建单]]")
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, opts)
		if res.Publishable {
			t.Fatalf("expected Publishable=false for cross-space trigger under default v1 policy")
		}
		assertHasDiagnostic(t, res.Diagnostics, 4, domain.SpawnIssueCrossSpaceDenied, 10)

		// Redaction context hides unreadable guard/event IDs in spawn diagnostics and clears SemanticDigest.
		redactedOpts := sampleLeasingSpawnOptions()
		redactedOpts.GuardRules["secret_circular_guard"] = domain.SpawnGuardRule{
			Predicate:    "secret_circular_guard",
			MangleClause: `secret_circular_guard(E) :- part_of(E, P).`,
		}
		redactedOpts.Redaction = &collab.RedactionContext{
			EntityID: "proc:leasing",
			Policy:   denyAllRulePolicy{},
		}
		secMD := sampleLeasingMarkdown("[[spawn:r_sec@on:type:property_viewing#key:customer,property#guard:secret_circular_guard#init:pending_viewing|密级守卫]]")
		secRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(secMD, redactedOpts)
		if secRes.SemanticDigest != "" {
			t.Fatalf("expected SemanticDigest cleared under denied redaction policy, got %q", secRes.SemanticDigest)
		}
		for _, d := range secRes.Diagnostics {
			if strings.Contains(d.Message, "secret_circular_guard") {
				t.Fatalf("redacted diagnostic leaked guard predicate name: %q", d.Message)
			}
		}
	})

	t.Run("external_markdown_seam_code_fence_and_hostile_syntax", func(t *testing.T) {
		t.Parallel()
		// Code fence, inline code, and escaped brackets are exempt.
		exemptMD := strings.Join([]string{
			"```markdown",
			"[[spawn:in_fence@on:type:property_viewing#key:customer|围栏内豁免]]",
			"```",
			"行内代码 `[[spawn:in_code@on:type:property_viewing#key:customer|行内豁免]]`",
			`转义 \[[spawn:escaped@on:type:property_viewing#key:customer|转义豁免]]`,
		}, "\n")
		prims, errs := collab.ParseWikiMarkdown(exemptMD, nil)
		if len(errs) != 0 || len(prims) != 0 {
			t.Fatalf("exempt spawn markers should produce 0 primitives and 0 errors, got prims=%d errs=%+v", len(prims), errs)
		}

		// Multi-byte UTF-8 CJK prefix verifies exact 1-based line, rune col, and UTF-16 offset.
		hostileLines := []struct {
			name string
			line string
		}{
			{name: "negative_spawn", line: "中文前缀[[!spawn:r1@on:type:property_viewing#key:customer|禁止否定]]"},
			{name: "missing_pipe", line: "中文前缀[[spawn:r1@on:type:property_viewing#key:customer]]"},
			{name: "missing_on", line: "中文前缀[[spawn:r1#key:customer|缺事件]]"},
			{name: "init_before_guard", line: "中文前缀[[spawn:r1@on:type:property_viewing#key:customer#init:a#guard:g|乱序]]"},
			{name: "unknown_marker", line: "中文前缀[[spawn:r1@on:type:property_viewing#key:customer#match:customer|非法标记]]"},
			{name: "duplicate_guard", line: "中文前缀[[spawn:r1@on:type:property_viewing#key:customer#guard:g1#guard:g2|重复守卫]]"},
		}
		for _, tc := range hostileLines {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				md := "第一行\n" + tc.line
				res, _ := collab.AnalyzeWikiMarkdownWithSpawn(md, sampleLeasingSpawnOptions())
				if res.Publishable || len(res.Diagnostics) == 0 {
					t.Fatalf("expected Axis 1 error for %s", tc.name)
				}
				d := res.Diagnostics[0]
				// Line 2, after 4 CJK runes -> Col 5; "第一行\n" is 4 UTF-16 units + 4 CJK units = 8.
				if d.Axis != 1 || d.Position.Line != 2 || d.Position.Col != 5 || d.Position.UTF16Offset != 8 {
					t.Fatalf("%s diagnostic pos = %+v (axis=%d), want line=2 col=5 utf16=8 axis=1", tc.name, d.Position, d.Axis)
				}
			})
		}

		// Zero-value structs fail closed cleanly without panicking.
		if err := (domain.ProcessInstanceOrigin{}).Validate(); !errors.Is(err, domain.ErrInvalidSpacePath) {
			t.Fatalf("zero ProcessInstanceOrigin err = %v, want ErrInvalidSpacePath", err)
		}
		zeroErr := domain.ValidateSpawnRule(domain.SpawnRuleSpec{}, domain.SpawnValidationContext{})
		if !errors.Is(zeroErr, domain.ErrInvalidSpawnSpec) || !errors.Is(zeroErr, domain.ErrSpawnMissingKey) {
			t.Fatalf("zero SpawnRuleSpec err = %v, want ErrInvalidSpawnSpec and ErrSpawnMissingKey", zeroErr)
		}
	})
}

type denyAllRulePolicy struct{}

func (denyAllRulePolicy) CanReadEntity(string) bool      { return false }
func (denyAllRulePolicy) CanReadObservation(string) bool { return false }
func (denyAllRulePolicy) CanSeeActiveLink(string) bool   { return false }
func (denyAllRulePolicy) CanReadRule(string) bool        { return false }

type denySingleEntityPolicy struct{ denied string }

func (p denySingleEntityPolicy) CanReadEntity(id string) bool   { return id != p.denied }
func (p denySingleEntityPolicy) CanReadObservation(string) bool { return true }
func (p denySingleEntityPolicy) CanSeeActiveLink(string) bool   { return true }
func (p denySingleEntityPolicy) CanReadRule(string) bool        { return true }

type denySingleRulePolicy struct{ denied string }

func (p denySingleRulePolicy) CanReadEntity(string) bool      { return true }
func (p denySingleRulePolicy) CanReadObservation(string) bool { return true }
func (p denySingleRulePolicy) CanSeeActiveLink(string) bool   { return true }
func (p denySingleRulePolicy) CanReadRule(id string) bool     { return id != p.denied }

func TestSpawnSpec_QCRegressions(t *testing.T) {
	t.Parallel()

	baseMD := strings.Join([]string{
		"[[process_meta:proc:leasing|leasing]]",
		"[[role:customer->type:person|customer]]",
		"[[state:pending*initial|pending]]",
	}, "\n") + "\n"
	spawnLine := "[[spawn:r@on:type:viewing#key:customer|spawn]]"

	newBaseOpts := func() collab.SpawnPokaYokeOptions {
		return collab.SpawnPokaYokeOptions{
			DefinitionSpace: "/sales",
			EventTypeRoles: map[string][]domain.RoleSpec{
				"type:viewing": {{Name: "customer", TargetType: "type:person", Required: true}},
			},
		}
	}

	t.Run("qc001_nil_event_type_roles_fails_closed_with_matching_control", func(t *testing.T) {
		t.Parallel()
		opts := newBaseOpts()
		opts.EventTypeRoles = nil
		res, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, opts)
		if res.Publishable {
			t.Fatalf("expected Publishable=false when EventTypeRoles is nil")
		}
		assertHasDiagnostic(t, res.Diagnostics, 2, domain.SpawnIssueUnmappedRole, 4)

		ctrlRes, ctrlSpecs := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, newBaseOpts())
		if !ctrlRes.Publishable || len(ctrlSpecs) != 1 {
			t.Fatalf("matching source schema control should pass, got publishable=%v diags=%+v", ctrlRes.Publishable, ctrlRes.Diagnostics)
		}
	})

	t.Run("qc002_nil_and_predicate_only_guard_catalogs_fail_closed", func(t *testing.T) {
		t.Parallel()
		guardedMD := baseMD + "[[spawn:r@on:type:viewing#key:customer#guard:eligible|spawn]]"

		nilCatalogRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(guardedMD, newBaseOpts())
		if nilCatalogRes.Publishable {
			t.Fatalf("expected Publishable=false for nil GuardRules catalog")
		}
		assertHasDiagnostic(t, nilCatalogRes.Diagnostics, 4, domain.SpawnIssueInvalidGuard, 4)

		predOnlyOpts := newBaseOpts()
		predOnlyOpts.GuardRules = map[string]domain.SpawnGuardRule{
			"eligible": {Predicate: "eligible"},
		}
		predOnlyRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(guardedMD, predOnlyOpts)
		if predOnlyRes.Publishable {
			t.Fatalf("expected Publishable=false for predicate-only guard entry")
		}
		assertHasDiagnostic(t, predOnlyRes.Diagnostics, 4, domain.SpawnIssueInvalidGuard, 4)

		safeOpts := newBaseOpts()
		safeOpts.GuardRules = map[string]domain.SpawnGuardRule{
			"eligible": {
				Predicate:    "eligible",
				MangleClause: `eligible(E) :- role(E, "customer", C).`,
			},
		}
		if safeRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(guardedMD, safeOpts); !safeRes.Publishable {
			t.Fatalf("safe event-only guard should pass, got %+v", safeRes.Diagnostics)
		}
		if omittedRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, newBaseOpts()); !omittedRes.Publishable {
			t.Fatalf("omitted guard control should pass, got %+v", omittedRes.Diagnostics)
		}
	})

	t.Run("qc003_role_cardinality_and_universal_target_type_coverage", func(t *testing.T) {
		t.Parallel()
		cardOpts := newBaseOpts()
		cardOpts.ProcessRoles = []domain.RoleSpec{{Name: "customer", TargetType: "type:person", MinCardinality: 2}}
		cardOpts.EventTypeRoles["type:viewing"][0].MaxCardinality = 1
		cardRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, cardOpts)
		if cardRes.Publishable {
			t.Fatalf("expected Publishable=false when event max=1 < process min=2")
		}
		assertHasDiagnostic(t, cardRes.Diagnostics, 2, domain.SpawnIssueUnmappedRole, 4)

		unionOpts := newBaseOpts()
		unionOpts.EventTypeRoles["type:viewing"][0].TargetTypes = []string{"type:person", "type:org"}
		unionRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, unionOpts)
		if unionRes.Publishable {
			t.Fatalf("expected Publishable=false when event allows person|org but process only allows person")
		}
		assertHasDiagnostic(t, unionRes.Diagnostics, 2, domain.SpawnIssueRoleTypeMismatch, 4)

		hierarchy := domain.NewTypeHierarchy()
		if err := hierarchy.AddSubtypeOf("type:vip_person", "type:person"); err != nil {
			t.Fatalf("AddSubtypeOf: %v", err)
		}
		subOpts := newBaseOpts()
		subOpts.TypeHierarchy = hierarchy
		subOpts.EventTypeRoles["type:viewing"] = []domain.RoleSpec{
			{Name: "customer", TargetType: "type:vip_person", Required: true},
		}
		if subRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, subOpts); !subRes.Publishable {
			t.Fatalf("compatible subtype control should pass, got %+v", subRes.Diagnostics)
		}
	})

	t.Run("qc004_explicit_init_requires_both_declared_and_initial", func(t *testing.T) {
		t.Parallel()
		spec := domain.SpawnRuleSpec{
			RuleID:                "r",
			EventTypeID:           "type:viewing",
			KeyRoles:              []string{"customer"},
			InitStateID:           "missing",
			DefinitionOriginSpace: "/sales",
			InstanceOwnerSpace:    "/sales",
		}
		ctx := domain.SpawnValidationContext{
			ProcessRoles:   []domain.RoleSpec{{Name: "customer", TargetType: "type:person"}},
			EventTypeRoles: newBaseOpts().EventTypeRoles,
		}
		if err := domain.ValidateSpawnRule(spec, ctx); !errors.Is(err, domain.ErrSpawnInvalidInitState) {
			t.Fatalf("nil topology err = %v, want ErrSpawnInvalidInitState", err)
		}

		ctx.DeclaredStates = []string{"pending"}
		ctx.InitialStates = []string{"missing"}
		if err := domain.ValidateSpawnRule(spec, ctx); !errors.Is(err, domain.ErrSpawnInvalidInitState) {
			t.Fatalf("undeclared initial err = %v, want ErrSpawnInvalidInitState", err)
		}

		spec.InitStateID = "pending"
		ctx.InitialStates = []string{"pending"}
		if err := domain.ValidateSpawnRule(spec, ctx); err != nil {
			t.Fatalf("declared initial control failed: %v", err)
		}
	})

	t.Run("qc005_definition_identity_and_ownership_spaces_required", func(t *testing.T) {
		t.Parallel()
		noDefOpts := newBaseOpts()
		noDefOpts.ProcessRoles = []domain.RoleSpec{{Name: "customer", TargetType: "type:person"}}
		noDefRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(spawnLine, noDefOpts)
		if noDefRes.Publishable {
			t.Fatalf("expected Publishable=false for spawn-only fragment without process identity")
		}
		assertHasDiagnostic(t, noDefRes.Diagnostics, 2, domain.SpawnIssueInvalidSpec, 1)

		noSpaceOpts := newBaseOpts()
		noSpaceOpts.DefinitionSpace = ""
		noSpaceRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, noSpaceOpts)
		if noSpaceRes.Publishable {
			t.Fatalf("expected Publishable=false when neither definition nor owner space is supplied")
		}
		assertHasDiagnostic(t, noSpaceRes.Diagnostics, 2, domain.SpawnIssueInvalidSpec, 4)

		okRes, okSpecs := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, newBaseOpts())
		if !okRes.Publishable || len(okSpecs) != 1 {
			t.Fatalf("valid identity and space should publish, got publishable=%v diags=%+v", okRes.Publishable, okRes.Diagnostics)
		}
		if okSpecs[0].DefinitionOriginSpace != "/sales" || okSpecs[0].InstanceOwnerSpace != "/sales" {
			t.Fatalf("origin spaces = (%q, %q), want (/sales, /sales)", okSpecs[0].DefinitionOriginSpace, okSpecs[0].InstanceOwnerSpace)
		}
	})

	t.Run("qc006_validation_uses_trusted_unredacted_roles", func(t *testing.T) {
		t.Parallel()
		trustedRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, newBaseOpts())
		if !trustedRes.Publishable {
			t.Fatalf("trusted control should be publishable: %+v", trustedRes.Diagnostics)
		}

		restrictedOpts := newBaseOpts()
		restrictedOpts.Redaction = &collab.RedactionContext{
			EntityID: "proc:leasing",
			Policy:   denySingleEntityPolicy{denied: "type:person"},
		}
		restrictedRes, _ := collab.AnalyzeWikiMarkdownWithSpawn(baseMD+spawnLine, restrictedOpts)
		if !restrictedRes.Publishable {
			t.Fatalf("restricted view should preserve publishability, got %+v", restrictedRes.Diagnostics)
		}
		if len(restrictedRes.StateMachine.Roles) != 1 || restrictedRes.StateMachine.Roles[0].TypeID != "[REDACTED]" {
			t.Fatalf("restricted IR should still mask denied role type, got %+v", restrictedRes.StateMachine.Roles)
		}
	})

	t.Run("qc007_restricted_output_omits_raw_specs_and_redacts_diagnostics", func(t *testing.T) {
		t.Parallel()
		guardedMD := baseMD + "[[spawn:r@on:type:viewing#key:customer#guard:guard_hidden|spawn]]"
		trustedOpts := newBaseOpts()
		trustedOpts.GuardRules = map[string]domain.SpawnGuardRule{
			"guard_hidden": {
				Predicate:    "guard_hidden",
				MangleClause: `guard_hidden(E) :- role(E, "customer", C).`,
			},
		}
		trustedRes, trustedSpecs := collab.AnalyzeWikiMarkdownWithSpawn(guardedMD, trustedOpts)
		if !trustedRes.Publishable || len(trustedSpecs) != 1 || trustedSpecs[0].GuardPredicate != "guard_hidden" {
			t.Fatalf("trusted control failed: publishable=%v specs=%+v diags=%+v", trustedRes.Publishable, trustedSpecs, trustedRes.Diagnostics)
		}

		restrictedOpts := trustedOpts
		restrictedOpts.Redaction = &collab.RedactionContext{
			EntityID: "proc:leasing",
			Policy:   denySingleRulePolicy{denied: "guard_hidden"},
		}
		restrictedRes, restrictedSpecs := collab.AnalyzeWikiMarkdownWithSpawn(guardedMD, restrictedOpts)
		if !restrictedRes.Publishable {
			t.Fatalf("restricted view changed publishability: %+v", restrictedRes.Diagnostics)
		}
		if len(restrictedSpecs) != 0 {
			t.Fatalf("restricted output must omit raw executable specs, got %+v", restrictedSpecs)
		}
		if restrictedRes.SemanticDigest != "" {
			t.Fatalf("restricted output must clear SemanticDigest when guard is denied, got %q", restrictedRes.SemanticDigest)
		}
	})
}

func assertHasDiagnostic(t *testing.T, diags []collab.PokaYokeDiagnostic, wantAxis int, wantCode string, wantLine int) {
	t.Helper()
	for _, d := range diags {
		if d.Axis == wantAxis && d.Code == wantCode && (wantLine == 0 || d.Position.Line == wantLine) {
			return
		}
	}
	t.Fatalf("expected diagnostic (axis=%d code=%s line=%d), got %+v", wantAxis, wantCode, wantLine, diags)
}
