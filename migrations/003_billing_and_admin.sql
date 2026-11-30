-- +goose Up
-- Wallets, payments, match unlocks and platform administration.

-- +goose StatementBegin
CREATE FUNCTION public.wallet_ledger_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'wallet_ledger is append-only';
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.audit_log_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only';
END
$$;
-- +goose StatementEnd

CREATE TABLE public.wallets (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid,
    company_id character varying(100),
    balance_paise bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT wallets_balance_paise_check CHECK ((balance_paise >= 0)),
    CONSTRAINT wallets_check CHECK (((user_id IS NULL) <> (company_id IS NULL))),
    CONSTRAINT wallets_company_id_key UNIQUE (company_id),
    CONSTRAINT wallets_pkey PRIMARY KEY (id),
    CONSTRAINT wallets_user_id_key UNIQUE (user_id),
    CONSTRAINT wallets_company_id_fkey FOREIGN KEY (company_id) REFERENCES public.companies(id),
    CONSTRAINT wallets_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id)
);

CREATE TABLE public.wallet_ledger (
    id bigint GENERATED ALWAYS AS IDENTITY,
    wallet_id uuid NOT NULL,
    kind text NOT NULL,
    amount_paise bigint NOT NULL,
    balance_after_paise bigint NOT NULL,
    actor_user_id uuid,
    ref_type text,
    ref_id text,
    idempotency_key text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT wallet_ledger_amount_paise_check CHECK ((amount_paise <> 0)),
    CONSTRAINT wallet_ledger_balance_after_paise_check CHECK ((balance_after_paise >= 0)),
    CONSTRAINT wallet_ledger_kind_check CHECK ((kind = ANY (ARRAY['topup'::text, 'apply'::text, 'job_post'::text, 'match_unlock'::text, 'refund'::text]))),
    CONSTRAINT wallet_ledger_idempotency_key_key UNIQUE (idempotency_key),
    CONSTRAINT wallet_ledger_pkey PRIMARY KEY (id),
    CONSTRAINT wallet_ledger_actor_user_id_fkey FOREIGN KEY (actor_user_id) REFERENCES public.users(id),
    CONSTRAINT wallet_ledger_wallet_id_fkey FOREIGN KEY (wallet_id) REFERENCES public.wallets(id)
);
CREATE INDEX idx_wallet_ledger_wallet ON public.wallet_ledger USING btree (wallet_id, id DESC);
CREATE TRIGGER wallet_ledger_append_only BEFORE DELETE OR UPDATE ON public.wallet_ledger FOR EACH ROW EXECUTE FUNCTION public.wallet_ledger_append_only();

CREATE TABLE public.payments (
    id uuid NOT NULL,
    gateway_order_id text NOT NULL,
    gateway_payment_id text,
    purpose text NOT NULL,
    wallet_id uuid,
    user_id uuid NOT NULL,
    amount_paise bigint NOT NULL,
    status text DEFAULT 'created'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    paid_at timestamp with time zone,
    job_id text,
    CONSTRAINT payments_amount_paise_check CHECK ((amount_paise > 0)),
    CONSTRAINT payments_purpose_check CHECK ((purpose = ANY (ARRAY['topup'::text, 'job_post'::text]))),
    CONSTRAINT payments_status_check CHECK ((status = ANY (ARRAY['created'::text, 'paid'::text]))),
    CONSTRAINT payments_target CHECK (((purpose = 'topup'::text) = (wallet_id IS NOT NULL))),
    CONSTRAINT payments_gateway_order_id_key UNIQUE (gateway_order_id),
    CONSTRAINT payments_pkey PRIMARY KEY (id),
    CONSTRAINT payments_job_id_fkey FOREIGN KEY (job_id) REFERENCES public.jobs(id) ON DELETE SET NULL,
    CONSTRAINT payments_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id),
    CONSTRAINT payments_wallet_id_fkey FOREIGN KEY (wallet_id) REFERENCES public.wallets(id)
);
CREATE INDEX idx_payments_job_captures ON public.payments USING btree (job_id, paid_at, id) WHERE (job_id IS NOT NULL);
CREATE INDEX idx_payments_paid_by_purpose ON public.payments USING btree (purpose, paid_at) WHERE (status = 'paid'::text);

CREATE TABLE public.search_unlocks (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    criteria_hash text NOT NULL,
    fee_paise bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT search_unlocks_fee_paise_check CHECK ((fee_paise >= 0)),
    CONSTRAINT search_unlocks_pkey PRIMARY KEY (id),
    CONSTRAINT search_unlocks_user_id_criteria_hash_key UNIQUE (user_id, criteria_hash),
    CONSTRAINT search_unlocks_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE TABLE public.audit_log (
    id bigint GENERATED ALWAYS AS IDENTITY,
    actor_id uuid,
    actor_type text NOT NULL,
    action text NOT NULL,
    target_id text NOT NULL,
    target_type text NOT NULL,
    changes_json jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT audit_log_actor_type_check CHECK ((actor_type = ANY (ARRAY['user'::text, 'company'::text, 'admin'::text]))),
    CONSTRAINT audit_log_target_type_check CHECK ((target_type = ANY (ARRAY['company'::text, 'job'::text, 'user'::text, 'term'::text, 'report'::text, 'subscription'::text, 'wallet'::text]))),
    CONSTRAINT audit_log_pkey PRIMARY KEY (id),
    CONSTRAINT audit_log_actor_id_fkey FOREIGN KEY (actor_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX idx_audit_log_actor ON public.audit_log USING btree (actor_id, created_at DESC);
CREATE INDEX idx_audit_log_target ON public.audit_log USING btree (target_type, target_id, created_at DESC);
CREATE TRIGGER audit_log_append_only BEFORE DELETE OR UPDATE ON public.audit_log FOR EACH ROW EXECUTE FUNCTION public.audit_log_append_only();

CREATE TABLE public.job_reports (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    job_id character varying(150) NOT NULL,
    reporter_id uuid,
    reason text NOT NULL,
    status text DEFAULT 'new'::text NOT NULL,
    moderation_note text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    resolved_at timestamp with time zone,
    CONSTRAINT job_reports_status_check CHECK ((status = ANY (ARRAY['new'::text, 'acknowledged'::text, 'resolved'::text]))),
    CONSTRAINT job_reports_pkey PRIMARY KEY (id),
    CONSTRAINT job_reports_job_id_fkey FOREIGN KEY (job_id) REFERENCES public.jobs(id) ON DELETE CASCADE,
    CONSTRAINT job_reports_reporter_id_fkey FOREIGN KEY (reporter_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX idx_job_reports_job ON public.job_reports USING btree (job_id);
CREATE INDEX idx_job_reports_status ON public.job_reports USING btree (status, created_at DESC);

CREATE TABLE public.subscriptions (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    duration_days integer NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    status text DEFAULT 'active'::text NOT NULL,
    created_by uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT subscriptions_duration_days_check CHECK ((duration_days > 0)),
    CONSTRAINT subscriptions_status_check CHECK ((status = ANY (ARRAY['active'::text, 'expired'::text]))),
    CONSTRAINT subscriptions_pkey PRIMARY KEY (id),
    CONSTRAINT subscriptions_created_by_fkey FOREIGN KEY (created_by) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT subscriptions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX idx_subscriptions_expiry ON public.subscriptions USING btree (status, expires_at);
CREATE INDEX idx_subscriptions_user ON public.subscriptions USING btree (user_id, status);

-- +goose Down
DROP TABLE public.subscriptions;
DROP TABLE public.job_reports;
DROP TABLE public.audit_log;
DROP TABLE public.search_unlocks;
DROP TABLE public.payments;
DROP TABLE public.wallet_ledger;
DROP TABLE public.wallets;
DROP FUNCTION public.audit_log_append_only();
DROP FUNCTION public.wallet_ledger_append_only();
