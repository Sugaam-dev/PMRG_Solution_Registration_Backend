-- Idempotent seed script for PMRG Internship Programme, Cohort, 6 Tracks, FAQs & Payment Fee.
-- Replaces legacy test track data and populates authoritative DB values.

BEGIN;

DO $$
DECLARE
    v_prog_id UUID;
    v_cohort_id UUID;
BEGIN
    SELECT id INTO v_prog_id FROM pmrg.programmes WHERE code = 'pmrg-intern-2026' LIMIT 1;
    IF v_prog_id IS NULL THEN
        INSERT INTO pmrg.programmes (code, name, description, is_active, max_tracks_selectable)
        VALUES (
            'pmrg-intern-2026',
            'PMRG 6-Month Engineering Internship',
            'A 6-month hybrid learning and live-project programme built to make you job-ready.',
            true,
            2
        )
        RETURNING id INTO v_prog_id;
    END IF;

    SELECT id INTO v_cohort_id FROM pmrg.cohorts WHERE code = 'cohort-2026-01' LIMIT 1;
    IF v_cohort_id IS NULL THEN
        INSERT INTO pmrg.cohorts (
            programme_id, code, name, status, registration_open, max_seats,
            duration_months, monthly_fee_paise, ppo_stipend_paise, indicative_ctc_label,
            installment2_due_month, slot_duration_minutes, cutoff_score, min_attendance_bps,
            weekly_target_hours_min, weekly_target_hours_max
        )
        VALUES (
            v_prog_id, 'cohort-2026-01', 'Batch 2026 - Intake 1', 'open', true, 60,
            6, 400000, 1200000, '₹3–4 LPA',
            2, 60, 70, 8500,
            35, 40
        )
        RETURNING id INTO v_cohort_id;
    ELSE
        UPDATE pmrg.cohorts
        SET duration_months = 6,
            monthly_fee_paise = 400000,
            ppo_stipend_paise = 1200000,
            indicative_ctc_label = '₹3–4 LPA',
            installment2_due_month = 2,
            cutoff_score = 70,
            min_attendance_bps = 8500,
            weekly_target_hours_min = 35,
            weekly_target_hours_max = 40,
            updated_at = now()
        WHERE id = v_cohort_id;
    END IF;

    -- Remove old unreferenced test tracks (or deactivate if referenced by existing enrollments)
    DELETE FROM pmrg.tracks t
    WHERE t.programme_id = v_prog_id
      AND t.slug = 'backend-engineering'
      AND NOT EXISTS (SELECT 1 FROM pmrg.enrollment_tracks et WHERE et.track_id = t.id);

    UPDATE pmrg.tracks
    SET is_active = false, updated_at = now()
    WHERE programme_id = v_prog_id
      AND slug = 'backend-engineering';

    -- Upsert the 6 canonical tracks
    INSERT INTO pmrg.tracks (
        programme_id, slug, badge, title, short_title, tagline, description,
        tools, capstone_example, accent_gradient, glow_color, display_order, is_active
    ) VALUES
    (
        v_prog_id, 'fullstack-web', 'Track 01',
        'Full-Stack Web Development', 'Full-Stack Web',
        'React, Next.js, TypeScript, Node.js & production REST APIs.',
        'Build responsive, accessible web applications end-to-end—covering modern React UI, state management, backend APIs, authentication, and cloud deployment.',
        '["React","Next.js","TypeScript","Node.js","PostgreSQL"]'::jsonb,
        'Multi-Role SaaS Portal with Auth, Analytics & Billing',
        'from-blue-500/20 via-cyan-400/10 to-transparent',
        'rgba(56, 189, 248, 0.35)',
        1, true
    ),
    (
        v_prog_id, 'backend-microservices', 'Track 02',
        'Backend & Microservices', 'Backend',
        'Java / Spring Boot, Python, Go, database design & Docker.',
        'Architect reliable REST APIs, microservices, relational schemas, caching, and containerized deployments with clean logging and automated integration tests.',
        '["Java / Spring Boot","Python / Go","PostgreSQL","REST APIs","Docker"]'::jsonb,
        'Multi-Tenant Telemetry & Billing Microservice',
        'from-cyan-500/20 via-blue-500/10 to-transparent',
        'rgba(37, 99, 235, 0.35)',
        2, true
    ),
    (
        v_prog_id, 'ai-ml-analytics', 'Track 03',
        'AI, ML & Data Analytics', 'AI / ML / Analytics',
        'Python, R, SQL, Scikit-Learn, PyTorch & BI dashboards.',
        'Master end-to-end data & ML pipelines—from SQL/Pandas data wrangling and statistical analysis in Python or R to model evaluation and inference APIs.',
        '["Python / R","Scikit-Learn","PyTorch","SQL & BI","FastAPI"]'::jsonb,
        'Customer Churn & Telecom Fault Predictor with BI Dashboard',
        'from-sky-400/20 via-blue-600/10 to-transparent',
        'rgba(14, 165, 233, 0.35)',
        3, true
    ),
    (
        v_prog_id, 'agentic-ai', 'Track 04',
        'Agentic AI & Copilots', 'Agentic AI',
        'Prompts, tool-use, RAG retrieval & human-in-the-loop review.',
        'Design autonomous multi-step AI agents that query enterprise knowledge bases, invoke tools safely, pass evaluation rubrics, and escalate to human reviewers.',
        '["LLM Tooling","RAG Pipelines","Vector DBs","Eval Suites","TypeScript / Python"]'::jsonb,
        'Internal Knowledge Assistant with Grounded Citations & Eval Guardrails',
        'from-indigo-500/20 via-sky-400/10 to-transparent',
        'rgba(99, 102, 241, 0.35)',
        4, true
    ),
    (
        v_prog_id, 'mobile-dev', 'Track 05',
        'Mobile App Development', 'Mobile Dev',
        'React Native, Flutter & native Android / iOS prototypes.',
        'Design and ship smooth cross-platform mobile apps with offline-first storage, push notifications, API integration, and store-ready release builds.',
        '["React Native","Flutter","TypeScript / Dart","REST APIs","Mobile UI"]'::jsonb,
        'Field-Ops & Attendance Mobile App with Live Sync',
        'from-blue-600/20 via-indigo-400/10 to-transparent',
        'rgba(59, 130, 246, 0.35)',
        5, true
    ),
    (
        v_prog_id, 'qa-automation', 'Track 06',
        'Quality Engineering & QA', 'QA Automation',
        'Playwright, API testing, STLC & CI/CD regression suites.',
        'Engineer automated UI and API test suites, design structured test plans, triage defects, and deliver verifiable release sign-off evidence.',
        '["Playwright","Postman","STLC","API Testing","CI/CD"]'::jsonb,
        'Automated End-to-End Web & API Regression Framework',
        'from-teal-500/20 via-cyan-500/10 to-transparent',
        'rgba(20, 184, 166, 0.35)',
        6, true
    )
    ON CONFLICT (slug) DO UPDATE SET
        programme_id = EXCLUDED.programme_id,
        badge = EXCLUDED.badge,
        title = EXCLUDED.title,
        short_title = EXCLUDED.short_title,
        tagline = EXCLUDED.tagline,
        description = EXCLUDED.description,
        tools = EXCLUDED.tools,
        capstone_example = EXCLUDED.capstone_example,
        accent_gradient = EXCLUDED.accent_gradient,
        glow_color = EXCLUDED.glow_color,
        display_order = EXCLUDED.display_order,
        is_active = true,
        updated_at = now();

    -- Seed Installment 1 programme payment fee (₹12,000 = 1,200,000 paise) if not already configured
    IF NOT EXISTS (SELECT 1 FROM pmrg.programme_payment_fees WHERE programme_id = v_prog_id AND active = true) THEN
        INSERT INTO pmrg.programme_payment_fees (programme_id, version, amount_paise, currency, active, configured_by)
        SELECT v_prog_id, COALESCE((SELECT MAX(version) FROM pmrg.programme_payment_fees WHERE programme_id = v_prog_id), 0) + 1, 1200000, 'INR', true, u.id
        FROM pmrg.app_users u
        ORDER BY u.created_at ASC
        LIMIT 1;
    END IF;

    -- Seed canonical FAQs for the cohort
    DELETE FROM pmrg.programme_faqs WHERE cohort_id = v_cohort_id;
    INSERT INTO pmrg.programme_faqs (cohort_id, question, answer, display_order, is_published) VALUES
    (
        v_cohort_id,
        'Who can register for the PMRG Internship Programme?',
        'Students from any college or university across India (B.Tech, B.E., BCA, MCA, B.Sc/M.Sc CS/IT, or recent graduates) can register. The programme is open to all colleges and runs in a hybrid format (35–40 hours/week).',
        1, true
    ),
    (
        v_cohort_id,
        'What happens right after I register and upload my resume?',
        'After filling your academic details and uploading your resume, you select a 1-hour interview/interaction slot configured by PMRG. Once booked, you''ll see the confirmation notification in your Intern Portal and can complete your Installment 1 fee payment to start.',
        2, true
    ),
    (
        v_cohort_id,
        'How does the ₹4,000/month fee and two-installment schedule work?',
        'The programme fee is ₹4,000/month for 6 months. After your interaction slot, you pay Installment 1 covering Months 1–3 (₹12,000). During Month 2, you pay Installment 2 covering Months 4–6 (₹12,000).',
        3, true
    ),
    (
        v_cohort_id,
        'How do I qualify for the ₹12,000/month stipend in Months 4–6?',
        'At the end of Month 3, every intern goes through a 100-point structured review (Technical Foundations 25%, Capstone 30%, SDLC/Agile 20%, Corporate Readiness 15%, Tech & HR Discussion 10%). Scoring 70/100 or higher with ≥85% attendance shortlists you for the PPO Pathway—unlocking live supervised projects and a ₹12,000/month stipend for Months 4–6.',
        4, true
    ),
    (
        v_cohort_id,
        'What is the full-time employment (PPO) offer after 6 months?',
        'Interns who successfully complete the PPO Pathway and their semester requirements are eligible for a full-time employment offer with an indicative annual CTC of ₹3–4 LPA, subject to final evaluation and role availability.',
        5, true
    );
END $$;

COMMIT;
