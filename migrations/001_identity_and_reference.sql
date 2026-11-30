-- +goose Up
-- Identity, sessions, settings, legal records and reference data.

-- +goose StatementBegin
CREATE FUNCTION public.refuse_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END;
$$;
-- +goose StatementEnd

CREATE TABLE public.users (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    iam_user_id character varying(255) NOT NULL,
    email character varying(255) NOT NULL,
    status character varying(50) DEFAULT 'active'::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    name character varying(255) DEFAULT ''::character varying NOT NULL,
    CONSTRAINT users_iam_user_id_key UNIQUE (iam_user_id),
    CONSTRAINT users_pkey PRIMARY KEY (id)
);

-- The portal stores encrypted IAM credentials and a separate access expiry.
CREATE TABLE public.sessions (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    access_expires_at timestamp with time zone NOT NULL,
    refresh_token_enc bytea NOT NULL,
    access_token_enc bytea NOT NULL,
    key_id text NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT sessions_pkey PRIMARY KEY (id),
    CONSTRAINT sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX idx_sessions_expires_at ON public.sessions USING btree (expires_at);
CREATE INDEX idx_sessions_user_id ON public.sessions USING btree (user_id);

-- A single row holds the portal's prices, quotas, and FX schedule.
CREATE TABLE public.settings (
    id boolean DEFAULT true NOT NULL,
    daily_free_applications integer DEFAULT 15 NOT NULL,
    apply_fee_paise bigint DEFAULT 500 NOT NULL,
    match_sort_fee_paise bigint DEFAULT 2000 NOT NULL,
    job_post_fee_paise bigint DEFAULT 0 NOT NULL,
    fx_refresh_time text DEFAULT '05:00'::text NOT NULL,
    updated_by uuid,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    free_applicant_visibility_days integer DEFAULT 30 NOT NULL,
    free_application_review_days integer DEFAULT 30 NOT NULL,
    free_grace_purge_days integer DEFAULT 10 NOT NULL,
    free_repost_fee_paise bigint DEFAULT 2000 NOT NULL,
    free_review_extend_fee_paise bigint DEFAULT 2000 NOT NULL,
    premium_applicant_visibility_days integer DEFAULT 30 NOT NULL,
    premium_application_review_days integer DEFAULT 30 NOT NULL,
    premium_grace_purge_days integer DEFAULT 10 NOT NULL,
    premium_repost_fee_paise bigint DEFAULT 2000 NOT NULL,
    premium_review_extend_fee_paise bigint DEFAULT 2000 NOT NULL,
    candidate_daily_rate_paise bigint DEFAULT 10000 NOT NULL,
    candidate_subscription_duration_days integer[] DEFAULT '{{7,15,30}}'::integer[],
    CONSTRAINT settings_apply_fee_paise_check CHECK (((apply_fee_paise >= 0) AND (apply_fee_paise <= 10000000))),
    CONSTRAINT settings_candidate_daily_rate_paise_check CHECK ((candidate_daily_rate_paise >= 0)),
    CONSTRAINT settings_daily_free_applications_check CHECK (((daily_free_applications >= 0) AND (daily_free_applications <= 1000))),
    CONSTRAINT settings_free_applicant_visibility_days_check CHECK ((free_applicant_visibility_days > 0)),
    CONSTRAINT settings_free_application_review_days_check CHECK ((free_application_review_days > 0)),
    CONSTRAINT settings_free_grace_purge_days_check CHECK ((free_grace_purge_days >= 0)),
    CONSTRAINT settings_free_repost_fee_paise_check CHECK ((free_repost_fee_paise >= 0)),
    CONSTRAINT settings_free_review_extend_fee_paise_check CHECK ((free_review_extend_fee_paise >= 0)),
    CONSTRAINT settings_fx_refresh_time_check CHECK ((fx_refresh_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'::text)),
    CONSTRAINT settings_id_check CHECK (id),
    CONSTRAINT settings_job_post_fee_paise_check CHECK (((job_post_fee_paise >= 0) AND (job_post_fee_paise <= 10000000))),
    CONSTRAINT settings_match_sort_fee_paise_check CHECK (((match_sort_fee_paise >= 0) AND (match_sort_fee_paise <= 10000000))),
    CONSTRAINT settings_premium_applicant_visibility_days_check CHECK ((premium_applicant_visibility_days > 0)),
    CONSTRAINT settings_premium_application_review_days_check CHECK ((premium_application_review_days > 0)),
    CONSTRAINT settings_premium_grace_purge_days_check CHECK ((premium_grace_purge_days >= 0)),
    CONSTRAINT settings_premium_repost_fee_paise_check CHECK ((premium_repost_fee_paise >= 0)),
    CONSTRAINT settings_premium_review_extend_fee_paise_check CHECK ((premium_review_extend_fee_paise >= 0)),
    CONSTRAINT settings_pkey PRIMARY KEY (id),
    CONSTRAINT settings_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE SET NULL
);
INSERT INTO public.settings DEFAULT VALUES;

-- Consent and account history survive anonymization of the user row.
CREATE TABLE public.consents (
    id bigserial,
    user_id uuid NOT NULL,
    ecosystem_id text NOT NULL,
    doc_id text NOT NULL,
    doc_version text NOT NULL,
    status text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT consents_status_check CHECK ((status = ANY (ARRAY['accepted'::text, 'withdrawn'::text]))),
    CONSTRAINT consents_pkey PRIMARY KEY (id)
);
CREATE INDEX idx_consents_user_doc ON public.consents USING btree (user_id, doc_id, id DESC);
CREATE TRIGGER consents_append_only BEFORE DELETE OR UPDATE ON public.consents FOR EACH ROW EXECUTE FUNCTION public.refuse_change();

CREATE TABLE public.account_events (
    id bigserial,
    user_id uuid NOT NULL,
    ecosystem_id text NOT NULL,
    kind text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_events_kind_check CHECK ((kind = ANY (ARRAY['created'::text, 'deleted'::text]))),
    CONSTRAINT account_events_pkey PRIMARY KEY (id)
);
CREATE INDEX idx_account_events_user ON public.account_events USING btree (user_id);
CREATE TRIGGER account_events_append_only BEFORE DELETE OR UPDATE ON public.account_events FOR EACH ROW EXECUTE FUNCTION public.refuse_change();

CREATE TABLE public.skills (
    id bigint GENERATED ALWAYS AS IDENTITY,
    name text NOT NULL,
    name_norm text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    merged_into bigint,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT skills_check CHECK (((status = 'merged'::text) = (merged_into IS NOT NULL))),
    CONSTRAINT skills_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 80))),
    CONSTRAINT skills_status_check CHECK ((status = ANY (ARRAY['verified'::text, 'pending'::text, 'merged'::text]))),
    CONSTRAINT skills_name_norm_key UNIQUE (name_norm),
    CONSTRAINT skills_pkey PRIMARY KEY (id),
    CONSTRAINT skills_created_by_fkey FOREIGN KEY (created_by) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT skills_merged_into_fkey FOREIGN KEY (merged_into) REFERENCES public.skills(id) ON DELETE CASCADE
);
CREATE INDEX idx_skills_status ON public.skills USING btree (status);

CREATE TABLE public.designations (
    id bigint GENERATED ALWAYS AS IDENTITY,
    name text NOT NULL,
    name_norm text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    merged_into bigint,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT designations_check CHECK (((status = 'merged'::text) = (merged_into IS NOT NULL))),
    CONSTRAINT designations_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 80))),
    CONSTRAINT designations_status_check CHECK ((status = ANY (ARRAY['verified'::text, 'pending'::text, 'merged'::text]))),
    CONSTRAINT designations_name_norm_key UNIQUE (name_norm),
    CONSTRAINT designations_pkey PRIMARY KEY (id),
    CONSTRAINT designations_created_by_fkey FOREIGN KEY (created_by) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT designations_merged_into_fkey FOREIGN KEY (merged_into) REFERENCES public.designations(id) ON DELETE CASCADE
);
CREATE INDEX idx_designations_status ON public.designations USING btree (status);

CREATE TABLE public.locations (
    id text NOT NULL,
    parent_id text,
    level text NOT NULL,
    name text NOT NULL,
    country_code character(2) NOT NULL,
    lat double precision,
    lng double precision,
    CONSTRAINT locations_level_check CHECK ((level = ANY (ARRAY['country'::text, 'region'::text, 'city'::text]))),
    CONSTRAINT locations_pkey PRIMARY KEY (id),
    CONSTRAINT locations_parent_id_fkey FOREIGN KEY (parent_id) REFERENCES public.locations(id) ON DELETE CASCADE
);
CREATE INDEX idx_locations_parent ON public.locations USING btree (parent_id);

CREATE TABLE public.exchange_rates (
    currency character(3) NOT NULL,
    rate_to_inr numeric(24,10) NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT exchange_rates_currency_check CHECK ((currency ~ '^[A-Z]{3}$'::text)),
    CONSTRAINT exchange_rates_rate_to_inr_check CHECK ((rate_to_inr > (0)::numeric)),
    CONSTRAINT exchange_rates_pkey PRIMARY KEY (currency)
);

CREATE TABLE public.published_assets (
    file text NOT NULL,
    kind text NOT NULL,
    content bytea NOT NULL,
    sha256 text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT published_assets_kind_check CHECK ((kind = ANY (ARRAY['skills'::text, 'designations'::text, 'locations'::text, 'rates'::text]))),
    CONSTRAINT published_assets_pkey PRIMARY KEY (file)
);
CREATE INDEX idx_published_assets_kind ON public.published_assets USING btree (kind, created_at DESC);

CREATE TABLE public.platform_stats (
    id boolean DEFAULT true NOT NULL,
    registered_users bigint DEFAULT 0 NOT NULL,
    hr_professionals bigint DEFAULT 0 NOT NULL,
    companies bigint DEFAULT 0 NOT NULL,
    open_jobs bigint DEFAULT 0 NOT NULL,
    countries_with_users bigint DEFAULT 0 NOT NULL,
    countries_with_jobs_companies bigint DEFAULT 0 NOT NULL,
    computed_at timestamp with time zone,
    CONSTRAINT platform_stats_id_check CHECK (id),
    CONSTRAINT platform_stats_pkey PRIMARY KEY (id)
);
INSERT INTO public.platform_stats DEFAULT VALUES;

-- +goose Down
DROP TABLE public.platform_stats;
DROP TABLE public.published_assets;
DROP TABLE public.exchange_rates;
DROP TABLE public.locations;
DROP TABLE public.designations;
DROP TABLE public.skills;
DROP TABLE public.account_events;
DROP TABLE public.consents;
DROP TABLE public.settings;
DROP TABLE public.sessions;
DROP TABLE public.users;
DROP FUNCTION public.refuse_change();
