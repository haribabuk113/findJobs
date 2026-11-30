-- +goose Up
-- Companies, hiring and candidate data.

CREATE TABLE public.companies (
    id character varying(100) NOT NULL,
    name character varying(255) NOT NULL,
    sector character varying(255) DEFAULT ''::character varying NOT NULL,
    size character varying(50) DEFAULT ''::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    slug text NOT NULL,
    tagline text DEFAULT ''::text NOT NULL,
    industries text[] DEFAULT '{}'::text[] NOT NULL,
    about text DEFAULT ''::text NOT NULL,
    website text DEFAULT ''::text NOT NULL,
    social_links jsonb DEFAULT '{}'::jsonb NOT NULL,
    founded_year integer,
    hq_location_id text,
    hq_country_code character(2),
    hq_address text DEFAULT ''::text NOT NULL,
    branch_location_ids text[] DEFAULT '{}'::text[] NOT NULL,
    logo_key text,
    banner_key text,
    created_by uuid,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    CONSTRAINT companies_founded_year_check CHECK (((founded_year >= 1800) AND (founded_year <= 2100))),
    CONSTRAINT companies_pkey PRIMARY KEY (id),
    CONSTRAINT companies_created_by_fkey FOREIGN KEY (created_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX idx_companies_branch_locations ON public.companies USING gin (branch_location_ids);
CREATE INDEX idx_companies_country ON public.companies USING btree (hq_country_code) WHERE (deleted_at IS NULL);
CREATE UNIQUE INDEX idx_companies_slug ON public.companies USING btree (slug);

CREATE TABLE public.company_members (
    company_id character varying(100) NOT NULL,
    user_id uuid NOT NULL,
    role text DEFAULT 'employee'::text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    started_on date,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    cap_type text DEFAULT 'monthly'::text NOT NULL,
    limit_paise bigint DEFAULT 0 NOT NULL,
    spent_paise bigint DEFAULT 0 NOT NULL,
    spent_month date,
    CONSTRAINT company_members_cap_type_check CHECK ((cap_type = ANY (ARRAY['monthly'::text, 'total'::text]))),
    CONSTRAINT company_members_limit_paise_check CHECK ((limit_paise >= 0)),
    CONSTRAINT company_members_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'hr'::text, 'employee'::text]))),
    CONSTRAINT company_members_spent_paise_check CHECK ((spent_paise >= 0)),
    CONSTRAINT company_members_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'current'::text, 'past'::text, 'rejected'::text]))),
    CONSTRAINT company_members_pkey PRIMARY KEY (company_id, user_id),
    CONSTRAINT company_members_company_id_fkey FOREIGN KEY (company_id) REFERENCES public.companies(id) ON DELETE CASCADE,
    CONSTRAINT company_members_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX idx_company_members_status ON public.company_members USING btree (company_id, status);
CREATE INDEX idx_company_members_user ON public.company_members USING btree (user_id);

CREATE TABLE public.company_products (
    id bigint GENERATED ALWAYS AS IDENTITY,
    company_id character varying(100) NOT NULL,
    "position" integer NOT NULL,
    name text NOT NULL,
    about text NOT NULL,
    url text DEFAULT ''::text NOT NULL,
    image_key text,
    CONSTRAINT company_products_pkey PRIMARY KEY (id),
    CONSTRAINT company_products_company_id_fkey FOREIGN KEY (company_id) REFERENCES public.companies(id) ON DELETE CASCADE
);
CREATE INDEX idx_company_products_company ON public.company_products USING btree (company_id, "position");

CREATE TABLE public.company_benefits (
    id bigint GENERATED ALWAYS AS IDENTITY,
    company_id character varying(100) NOT NULL,
    "position" integer NOT NULL,
    title text NOT NULL,
    details text DEFAULT ''::text NOT NULL,
    icon text NOT NULL,
    CONSTRAINT company_benefits_icon_check CHECK ((icon = ANY (ARRAY['heart'::text, 'laptop'::text, 'coffee'::text, 'spark'::text, 'money'::text]))),
    CONSTRAINT company_benefits_pkey PRIMARY KEY (id),
    CONSTRAINT company_benefits_company_id_fkey FOREIGN KEY (company_id) REFERENCES public.companies(id) ON DELETE CASCADE
);
CREATE INDEX idx_company_benefits_company ON public.company_benefits USING btree (company_id, "position");

CREATE TABLE public.jobs (
    id character varying(150) NOT NULL,
    company_id character varying(100),
    title character varying(255) NOT NULL,
    category character varying(100) DEFAULT ''::character varying NOT NULL,
    level character varying(50) DEFAULT ''::character varying NOT NULL,
    summary text DEFAULT ''::text NOT NULL,
    location_type character varying(20) DEFAULT 'specific'::character varying NOT NULL,
    location_label character varying(255) DEFAULT ''::character varying NOT NULL,
    location_ids text[] DEFAULT '{}'::text[] NOT NULL,
    salary_min numeric(14,2),
    salary_max numeric(14,2),
    currency character(3) DEFAULT 'INR'::bpchar NOT NULL,
    salary_min_inr numeric(16,2),
    normalized_inr_amount numeric(16,2),
    hide_salary boolean DEFAULT false NOT NULL,
    notice_periods text[] DEFAULT '{}'::text[] NOT NULL,
    benefits text[] DEFAULT '{}'::text[] NOT NULL,
    relocation character varying(50) DEFAULT ''::character varying NOT NULL,
    experience_years integer DEFAULT 0 NOT NULL,
    interview_rounds integer DEFAULT 0 NOT NULL,
    tier character varying(20) NOT NULL,
    application character varying(20) NOT NULL,
    views integer DEFAULT 0 NOT NULL,
    recruiter_actions integer DEFAULT 0 NOT NULL,
    is_visible boolean DEFAULT true NOT NULL,
    posted_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    recruiter_id uuid,
    company_name_text text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'active'::text NOT NULL,
    share_hash text NOT NULL,
    external_url text DEFAULT ''::text NOT NULL,
    description_md text DEFAULT ''::text NOT NULL,
    interview_stages text[] DEFAULT '{}'::text[] NOT NULL,
    work_modes text[] DEFAULT '{}'::text[] NOT NULL,
    work_types text[] DEFAULT '{}'::text[] NOT NULL,
    skill_ids bigint[] DEFAULT '{}'::bigint[] NOT NULL,
    designation_id bigint,
    outbound_clicks integer DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    post_idempotency_key text,
    CONSTRAINT jobs_application_check CHECK (((application)::text = ANY ((ARRAY['Easy apply'::character varying, 'External'::character varying, 'Email'::character varying])::text[]))),
    CONSTRAINT jobs_check CHECK (((salary_min IS NULL) OR (salary_max IS NULL) OR (salary_min <= salary_max))),
    CONSTRAINT jobs_experience_years_check CHECK ((experience_years >= 0)),
    CONSTRAINT jobs_interview_rounds_check CHECK ((interview_rounds >= 0)),
    CONSTRAINT jobs_location_type_check CHECK (((location_type)::text = ANY ((ARRAY['specific'::character varying, 'world_remote'::character varying])::text[]))),
    CONSTRAINT jobs_status_check CHECK ((status = ANY (ARRAY['active'::text, 'closed'::text, 'pending_payment'::text]))),
    CONSTRAINT jobs_tier_check CHECK (((tier)::text = ANY ((ARRAY['Free'::character varying, 'Premium'::character varying])::text[]))),
    CONSTRAINT jobs_work_modes_valid CHECK ((work_modes <@ ARRAY['Remote'::text, 'Hybrid'::text, 'On-site'::text])),
    CONSTRAINT jobs_pkey PRIMARY KEY (id),
    CONSTRAINT jobs_post_idempotency_key UNIQUE (recruiter_id, post_idempotency_key),
    CONSTRAINT jobs_company_id_fkey FOREIGN KEY (company_id) REFERENCES public.companies(id),
    CONSTRAINT jobs_designation_ref_fkey FOREIGN KEY (designation_id) REFERENCES public.designations(id) ON DELETE SET NULL,
    CONSTRAINT jobs_recruiter_id_fkey FOREIGN KEY (recruiter_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX idx_jobs_company ON public.jobs USING btree (company_id, posted_at DESC);
CREATE INDEX idx_jobs_designation ON public.jobs USING btree (designation_id);
CREATE INDEX idx_jobs_location_ids ON public.jobs USING gin (location_ids);
CREATE INDEX idx_jobs_notice_periods ON public.jobs USING gin (notice_periods);
CREATE INDEX idx_jobs_public_posted ON public.jobs USING btree (posted_at DESC) WHERE (is_visible AND ((tier)::text <> 'Free'::text));
CREATE INDEX idx_jobs_recruiter ON public.jobs USING btree (recruiter_id, posted_at DESC);
CREATE INDEX idx_jobs_salary ON public.jobs USING btree (normalized_inr_amount);
CREATE UNIQUE INDEX idx_jobs_share_hash ON public.jobs USING btree (share_hash);
CREATE INDEX idx_jobs_skill_ids ON public.jobs USING gin (skill_ids);
CREATE INDEX idx_jobs_title_fts ON public.jobs USING gin (to_tsvector('english'::regconfig, (title)::text));
CREATE INDEX idx_jobs_work_modes ON public.jobs USING gin (work_modes);
CREATE INDEX idx_jobs_work_types ON public.jobs USING gin (work_types);

CREATE TABLE public.job_drafts (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    form jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT job_drafts_pkey PRIMARY KEY (id),
    CONSTRAINT job_drafts_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX idx_job_drafts_user ON public.job_drafts USING btree (user_id, updated_at DESC);

CREATE TABLE public.profiles (
    user_id uuid NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    headline text DEFAULT ''::text NOT NULL,
    location_label text DEFAULT ''::text NOT NULL,
    website text DEFAULT ''::text NOT NULL,
    about text DEFAULT ''::text NOT NULL,
    about_updated_at timestamp with time zone,
    photo_key text,
    gender text DEFAULT ''::text NOT NULL,
    pronouns text DEFAULT ''::text NOT NULL,
    contact_email text DEFAULT ''::text NOT NULL,
    phone text DEFAULT ''::text NOT NULL,
    experience_years integer DEFAULT 0 NOT NULL,
    notice_period text DEFAULT ''::text NOT NULL,
    last_working_date date,
    salary_currency character(3) DEFAULT 'INR'::bpchar NOT NULL,
    current_salary numeric(16,2) DEFAULT 0 NOT NULL,
    expected_salary numeric(16,2) DEFAULT 0 NOT NULL,
    expected_salary_inr numeric(18,2),
    hourly_rate numeric(12,2) DEFAULT 0 NOT NULL,
    work_types text[] DEFAULT '{}'::text[] NOT NULL,
    location_ids text[] DEFAULT '{}'::text[] NOT NULL,
    designation_ids bigint[] DEFAULT '{}'::bigint[] NOT NULL,
    open_to_remote boolean DEFAULT false NOT NULL,
    work_mode text DEFAULT ''::text NOT NULL,
    relocation text DEFAULT ''::text NOT NULL,
    is_public boolean DEFAULT true NOT NULL,
    open_to_work boolean DEFAULT true NOT NULL,
    details jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    current_salary_visibility text DEFAULT 'hidden'::text NOT NULL,
    expected_salary_visibility text DEFAULT 'applied'::text NOT NULL,
    hourly_rate_visibility text DEFAULT 'applied'::text NOT NULL,
    resume_visibility text DEFAULT 'applied'::text NOT NULL,
    contact_visibility text DEFAULT 'applied'::text NOT NULL,
    current_salary_period text DEFAULT 'year'::text NOT NULL,
    expected_salary_period text DEFAULT 'year'::text NOT NULL,
    availability text DEFAULT ''::text NOT NULL,
    available_from date,
    notice_value integer,
    notice_unit text DEFAULT ''::text NOT NULL,
    travel text DEFAULT ''::text NOT NULL,
    current_company text DEFAULT ''::text NOT NULL,
    current_location_id text,
    current_work_arrangement text DEFAULT ''::text NOT NULL,
    current_work_type text DEFAULT ''::text NOT NULL,
    resume_key text,
    resume_uploaded_at timestamp with time zone,
    CONSTRAINT profiles_contact_visibility_check CHECK ((contact_visibility = ANY (ARRAY['all'::text, 'applied'::text]))),
    CONSTRAINT profiles_current_salary_check CHECK ((current_salary >= (0)::numeric)),
    CONSTRAINT profiles_current_salary_period_check CHECK ((current_salary_period = ANY (ARRAY['year'::text, 'month'::text, 'hour'::text]))),
    CONSTRAINT profiles_current_salary_visibility_check CHECK ((current_salary_visibility = ANY (ARRAY['all'::text, 'applied'::text, 'hidden'::text]))),
    CONSTRAINT profiles_expected_salary_check CHECK ((expected_salary >= (0)::numeric)),
    CONSTRAINT profiles_expected_salary_period_check CHECK ((expected_salary_period = ANY (ARRAY['year'::text, 'month'::text, 'hour'::text]))),
    CONSTRAINT profiles_expected_salary_visibility_check CHECK ((expected_salary_visibility = ANY (ARRAY['all'::text, 'applied'::text]))),
    CONSTRAINT profiles_experience_years_check CHECK (((experience_years >= 0) AND (experience_years <= 99))),
    CONSTRAINT profiles_hourly_rate_check CHECK ((hourly_rate >= (0)::numeric)),
    CONSTRAINT profiles_hourly_rate_visibility_check CHECK ((hourly_rate_visibility = ANY (ARRAY['all'::text, 'applied'::text]))),
    CONSTRAINT profiles_notice_unit_check CHECK ((notice_unit = ANY (ARRAY[''::text, 'days'::text, 'weeks'::text, 'months'::text]))),
    CONSTRAINT profiles_notice_value_check CHECK (((notice_value >= 0) AND (notice_value <= 365))),
    CONSTRAINT profiles_resume_visibility_check CHECK ((resume_visibility = ANY (ARRAY['all'::text, 'applied'::text]))),
    CONSTRAINT profiles_slug_check CHECK ((slug ~ '^[a-z0-9-]{3,50}$'::text)),
    CONSTRAINT profiles_pkey PRIMARY KEY (user_id),
    CONSTRAINT profiles_slug_key UNIQUE (slug),
    CONSTRAINT profiles_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX idx_profiles_designation_ids ON public.profiles USING gin (designation_ids);
CREATE INDEX idx_profiles_location_ids ON public.profiles USING gin (location_ids);

CREATE TABLE public.profile_skills (
    user_id uuid NOT NULL,
    skill_id bigint NOT NULL,
    group_name text NOT NULL,
    "position" integer NOT NULL,
    CONSTRAINT profile_skills_pkey PRIMARY KEY (user_id, skill_id),
    CONSTRAINT profile_skills_skill_id_fkey FOREIGN KEY (skill_id) REFERENCES public.skills(id) ON DELETE CASCADE,
    CONSTRAINT profile_skills_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.profiles(user_id) ON DELETE CASCADE
);
CREATE INDEX idx_profile_skills_skill ON public.profile_skills USING btree (skill_id);

CREATE TABLE public.profile_experiences (
    user_id uuid NOT NULL,
    "position" integer NOT NULL,
    company_id character varying(100),
    company_name text NOT NULL,
    work_type text NOT NULL,
    start_month text NOT NULL,
    end_month text,
    is_current boolean DEFAULT false NOT NULL,
    verification text DEFAULT 'unverified'::text NOT NULL,
    location_id text,
    work_arrangement text DEFAULT ''::text NOT NULL,
    roles jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT profile_experiences_end_month_check CHECK ((end_month ~ '^\d{4}-\d{2}$'::text)),
    CONSTRAINT profile_experiences_start_month_check CHECK ((start_month ~ '^\d{4}-\d{2}$'::text)),
    CONSTRAINT profile_experiences_verification_check CHECK ((verification = ANY (ARRAY['unverified'::text, 'pending'::text, 'verified'::text, 'rejected'::text]))),
    CONSTRAINT profile_experiences_pkey PRIMARY KEY (user_id, "position"),
    CONSTRAINT profile_experiences_company_id_fkey FOREIGN KEY (company_id) REFERENCES public.companies(id) ON DELETE SET NULL,
    CONSTRAINT profile_experiences_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.profiles(user_id) ON DELETE CASCADE
);
CREATE INDEX idx_profile_experiences_company ON public.profile_experiences USING btree (company_id);

CREATE TABLE public.profile_events (
    user_id uuid NOT NULL,
    kind text NOT NULL,
    source text NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    count bigint DEFAULT 1 NOT NULL,
    CONSTRAINT profile_events_count_check CHECK ((count > 0)),
    CONSTRAINT profile_events_kind_check CHECK ((kind = ANY (ARRAY['view'::text, 'resume_view'::text, 'resume_download'::text]))),
    CONSTRAINT profile_events_source_check CHECK ((source = ANY (ARRAY['search'::text, 'direct'::text]))),
    CONSTRAINT profile_events_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.profiles(user_id) ON DELETE CASCADE
);
CREATE INDEX idx_profile_events_at ON public.profile_events USING btree (at);
CREATE INDEX idx_profile_events_user_id ON public.profile_events USING btree (user_id);

CREATE TABLE public.profile_daily_stats (
    user_id uuid NOT NULL,
    day date NOT NULL,
    views_search bigint DEFAULT 0 NOT NULL,
    views_direct bigint DEFAULT 0 NOT NULL,
    resume_views bigint DEFAULT 0 NOT NULL,
    resume_downloads bigint DEFAULT 0 NOT NULL,
    CONSTRAINT profile_daily_stats_pkey PRIMARY KEY (user_id, day),
    CONSTRAINT profile_daily_stats_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.profiles(user_id) ON DELETE CASCADE
);

CREATE TABLE public.profile_event_batches (
    id text NOT NULL,
    applied_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT profile_event_batches_pkey PRIMARY KEY (id)
);

CREATE TABLE public.applications (
    user_id uuid NOT NULL,
    job_id character varying(150) NOT NULL,
    calculated_match_score_pct integer,
    submitted_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    apply_type text DEFAULT 'platform'::text NOT NULL,
    matched_skill_ids bigint[] DEFAULT '{}'::bigint[] NOT NULL,
    unmatched_skill_ids bigint[] DEFAULT '{}'::bigint[] NOT NULL,
    stage text DEFAULT 'new'::text NOT NULL,
    stage_updated_at timestamp with time zone,
    paid boolean DEFAULT false NOT NULL,
    dossier jsonb DEFAULT '{}'::jsonb NOT NULL,
    status text DEFAULT 'open'::text NOT NULL,
    cancelled_at timestamp with time zone,
    CONSTRAINT applications_apply_type_check CHECK ((apply_type = ANY (ARRAY['platform'::text, 'external'::text]))),
    CONSTRAINT applications_calculated_match_score_pct_check CHECK (((calculated_match_score_pct >= 0) AND (calculated_match_score_pct <= 100))),
    CONSTRAINT applications_stage_check CHECK ((stage = ANY (ARRAY['new'::text, 'shortlisted'::text, 'contacted'::text, 'rejected'::text]))),
    CONSTRAINT applications_status_check CHECK ((status = ANY (ARRAY['open'::text, 'cancelled'::text]))),
    CONSTRAINT applications_id_key UNIQUE (id),
    CONSTRAINT applications_pkey PRIMARY KEY (user_id, job_id),
    CONSTRAINT applications_job_id_fkey FOREIGN KEY (job_id) REFERENCES public.jobs(id) ON DELETE CASCADE,
    CONSTRAINT applications_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX idx_applications_job ON public.applications USING btree (job_id, submitted_at DESC);

CREATE TABLE public.apply_quota (
    user_id uuid NOT NULL,
    day_ist date NOT NULL,
    used integer DEFAULT 0 NOT NULL,
    CONSTRAINT apply_quota_used_check CHECK ((used >= 0)),
    CONSTRAINT apply_quota_pkey PRIMARY KEY (user_id, day_ist),
    CONSTRAINT apply_quota_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE TABLE public.saved_jobs (
    user_id uuid NOT NULL,
    job_id character varying(150) NOT NULL,
    saved_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT saved_jobs_pkey PRIMARY KEY (user_id, job_id),
    CONSTRAINT saved_jobs_job_id_fkey FOREIGN KEY (job_id) REFERENCES public.jobs(id) ON DELETE CASCADE,
    CONSTRAINT saved_jobs_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX idx_saved_jobs_job_id ON public.saved_jobs USING btree (job_id);
CREATE INDEX idx_saved_jobs_user ON public.saved_jobs USING btree (user_id, saved_at DESC);

-- +goose Down
DROP TABLE public.saved_jobs;
DROP TABLE public.apply_quota;
DROP TABLE public.applications;
DROP TABLE public.profile_event_batches;
DROP TABLE public.profile_daily_stats;
DROP TABLE public.profile_events;
DROP TABLE public.profile_experiences;
DROP TABLE public.profile_skills;
DROP TABLE public.profiles;
DROP TABLE public.job_drafts;
DROP TABLE public.jobs;
DROP TABLE public.company_benefits;
DROP TABLE public.company_products;
DROP TABLE public.company_members;
DROP TABLE public.companies;
