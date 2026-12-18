-- +goose Up

CREATE TABLE ledger_settings (
    tenant_id          uuid NOT NULL REFERENCES tenants (id),
    company_id         uuid NOT NULL,
    closed_until       date, -- nothing posts on or before this date
    fiscal_start_month int NOT NULL DEFAULT 1 CHECK (fiscal_start_month BETWEEN 1 AND 12),
    PRIMARY KEY (tenant_id, company_id),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE ledger_accounts (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    code       text NOT NULL CHECK (btrim(code) <> ''),
    name       text NOT NULL CHECK (btrim(name) <> ''),
    category   text NOT NULL CHECK (category IN (
        'current_asset', 'non_current_asset', 'current_liability', 'non_current_liability', 'equity', 'other_comprehensive_income',
        'revenue', 'cost_of_sales', 'operating_expense', 'other_operating_income', 'other_operating_expense',
        'investment_income', 'investment_expense', 'finance_cost', 'income_tax', 'discontinued_operation')),
    role       text CHECK (role <> ''), -- how modules find the account, e.g. receivable
    parent_id  uuid,
    heading    boolean NOT NULL DEFAULT false, -- groups other accounts, never posted to
    cash_flow  text CHECK (cash_flow IN ('cash', 'operating', 'investing', 'financing')), -- NULL follows the heading above, then the category
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, company_id, code),
    UNIQUE (tenant_id, company_id, role),
    UNIQUE (tenant_id, company_id, id),
    UNIQUE (tenant_id, company_id, category, id),
    CHECK (role IS NULL OR NOT heading),
    -- Includes the category, so an account always sits under a heading of its own category.
    FOREIGN KEY (tenant_id, company_id, category, parent_id) REFERENCES ledger_accounts (tenant_id, company_id, category, id),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX ON ledger_accounts (tenant_id, company_id, parent_id);

-- +goose StatementBegin
CREATE FUNCTION check_account_parent() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    up uuid := NEW.parent_id;
    is_heading boolean;
BEGIN
    IF up IS NULL THEN RETURN NEW; END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended('ledger_accounts' || NEW.company_id, 0)); -- one move at a time
    SELECT heading INTO is_heading FROM ledger_accounts WHERE id = up;
    IF is_heading IS FALSE THEN RAISE EXCEPTION 'the parent account must be a heading'; END IF;
    WHILE up IS NOT NULL LOOP
        IF up = NEW.id THEN RAISE EXCEPTION 'an account cannot be placed under itself'; END IF;
        SELECT parent_id INTO up FROM ledger_accounts WHERE id = up;
    END LOOP;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER parent BEFORE INSERT OR UPDATE OF parent_id ON ledger_accounts
    FOR EACH ROW EXECUTE FUNCTION check_account_parent();

-- A department, project or anything else a company wants to follow next to its branches.
CREATE TABLE cost_centers (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    code       text NOT NULL CHECK (btrim(code) <> ''),
    name       text NOT NULL CHECK (btrim(name) <> ''),
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, company_id, code),
    UNIQUE (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE
);

-- Not in the books yet, so it may be incomplete, changed and deleted.
CREATE TABLE journal_drafts (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    company_id  uuid NOT NULL,
    date        date NOT NULL,
    description text NOT NULL,
    lines       jsonb NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX ON journal_drafts (tenant_id, company_id);

-- Document numbers without gaps. Taking one locks the series until the transaction ends.
CREATE TABLE number_series (
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    series     text NOT NULL,
    last       bigint NOT NULL,
    PRIMARY KEY (tenant_id, company_id, series),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE journals (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants (id),
    company_id  uuid NOT NULL,
    number      text NOT NULL,
    date        date NOT NULL,
    description text NOT NULL,
    source      text NOT NULL CHECK (source <> ''), -- the module that posted it, e.g. manual
    source_id   uuid,                               -- its document
    reverses    uuid,
    total       numeric(20, 2) NOT NULL CHECK (total > 0), -- of the debits, and of the credits
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, company_id, number),
    UNIQUE (tenant_id, company_id, id),
    UNIQUE (tenant_id, company_id, reverses),
    FOREIGN KEY (tenant_id, company_id) REFERENCES companies (tenant_id, id),
    FOREIGN KEY (tenant_id, company_id, reverses) REFERENCES journals (tenant_id, company_id, id)
);
CREATE UNIQUE INDEX journals_one_per_document ON journals (tenant_id, company_id, source, source_id) WHERE reverses IS NULL;
CREATE INDEX ON journals (tenant_id, company_id, date);

CREATE TABLE journal_lines (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id  uuid NOT NULL REFERENCES tenants (id),
    company_id uuid NOT NULL,
    journal_id uuid NOT NULL,
    account_id uuid NOT NULL,
    branch_id  uuid,
    cost_center_id uuid,
    memo       text NOT NULL DEFAULT '',
    debit      numeric(20, 2) NOT NULL CHECK (debit >= 0),
    credit     numeric(20, 2) NOT NULL CHECK (credit >= 0),
    currency       char(3) CHECK (currency ~ '^[A-Z]{3}$'), -- the original amount, when it was not in base currency
    foreign_amount numeric(20, 2) CHECK (foreign_amount > 0),
    CHECK ((currency IS NULL) = (foreign_amount IS NULL)),
    CHECK ((debit = 0) <> (credit = 0)),
    FOREIGN KEY (tenant_id, company_id, journal_id) REFERENCES journals (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id, account_id) REFERENCES ledger_accounts (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id, branch_id) REFERENCES branches (tenant_id, company_id, id),
    FOREIGN KEY (tenant_id, company_id, cost_center_id) REFERENCES cost_centers (tenant_id, company_id, id)
);
CREATE INDEX ON journal_lines (tenant_id, company_id, journal_id);
CREATE INDEX ON journal_lines (tenant_id, company_id, account_id);
CREATE INDEX ON journal_lines (tenant_id, company_id, branch_id);
CREATE INDEX ON journal_lines (tenant_id, company_id, cost_center_id);

-- At commit every journal must balance and equal its total. Because the total is fixed,
-- this also stops lines from being added to an old journal.
-- +goose StatementBegin
CREATE FUNCTION check_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    journal uuid;
    ok boolean;
BEGIN
    IF TG_TABLE_NAME = 'journals' THEN journal := NEW.id; ELSE journal := NEW.journal_id; END IF;
    SELECT sum(l.debit) = j.total AND sum(l.credit) = j.total INTO ok
    FROM journals j JOIN journal_lines l ON l.journal_id = j.id AND l.tenant_id = j.tenant_id AND l.company_id = j.company_id
    WHERE j.id = journal GROUP BY j.total;
    IF ok IS NOT TRUE THEN
        RAISE EXCEPTION 'journal % does not balance', journal USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER balanced AFTER INSERT ON journals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_journal();
CREATE CONSTRAINT TRIGGER balanced AFTER INSERT ON journal_lines
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_journal();

-- The share lock makes closing wait for postings that are still running, and the other way around.
-- +goose StatementBegin
CREATE FUNCTION check_period() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE closed date;
BEGIN
    SELECT closed_until INTO STRICT closed FROM ledger_settings
    WHERE tenant_id = NEW.tenant_id AND company_id = NEW.company_id FOR SHARE;
    IF NEW.date <= closed THEN
        RAISE EXCEPTION 'the period is closed until %', closed USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER open_period BEFORE INSERT ON journals FOR EACH ROW EXECUTE FUNCTION check_period();

-- Every company starts with settings and this chart. It is our own starter list, see docs/ACCOUNTING.md.
-- +goose StatementBegin
CREATE FUNCTION create_ledger(tenant uuid, company uuid) RETURNS void LANGUAGE sql AS $$
    INSERT INTO ledger_settings (tenant_id, company_id) VALUES (tenant, company);
    WITH chart (code, name, category, role, parent, cash_flow) AS (VALUES -- headings first
        -- Depreciation is "investing" so that it cancels out against the accumulated depreciation,
        -- also when an asset is sold. That leaves exactly the cash paid and received for assets.
        ('1110', 'Kas dan Setara Kas', 'current_asset', NULL, NULL, 'cash'),
        ('1120', 'Piutang', 'current_asset', NULL, NULL, NULL),
        ('1130', 'Persediaan', 'current_asset', NULL, NULL, NULL),
        ('1140', 'Pajak Dibayar Dimuka', 'current_asset', NULL, NULL, NULL),
        ('1150', 'Uang Muka dan Biaya Dibayar Dimuka', 'current_asset', NULL, NULL, NULL),
        ('1160', 'Investasi Jangka Pendek', 'current_asset', NULL, NULL, 'investing'),
        ('1210', 'Aset Tetap', 'non_current_asset', NULL, NULL, NULL),
        ('1220', 'Aset Takberwujud', 'non_current_asset', NULL, NULL, NULL),
        ('1230', 'Aset Tidak Lancar Lainnya', 'non_current_asset', NULL, NULL, NULL),
        ('2110', 'Utang Usaha dan Utang Lainnya', 'current_liability', NULL, NULL, NULL),
        ('2120', 'Utang Pajak', 'current_liability', NULL, NULL, NULL),
        ('2130', 'Utang kepada Karyawan', 'current_liability', NULL, NULL, NULL),
        ('2140', 'Pinjaman Jangka Pendek', 'current_liability', NULL, NULL, 'financing'),
        ('2210', 'Pinjaman Jangka Panjang', 'non_current_liability', NULL, NULL, NULL),
        ('2220', 'Liabilitas Jangka Panjang Lainnya', 'non_current_liability', NULL, NULL, 'operating'),
        ('6100', 'Beban Karyawan', 'operating_expense', NULL, NULL, NULL),
        ('6200', 'Beban Penjualan dan Pemasaran', 'operating_expense', NULL, NULL, NULL),
        ('6300', 'Beban Umum dan Administrasi', 'operating_expense', NULL, NULL, NULL),
        ('6400', 'Beban Penyusutan dan Amortisasi', 'operating_expense', NULL, NULL, 'investing'),
        ('1111', 'Kas', 'current_asset', 'cash', '1110', 'cash'),
        ('1112', 'Kas Kecil', 'current_asset', 'petty_cash', '1110', 'cash'),
        ('1113', 'Bank', 'current_asset', 'bank', '1110', 'cash'),
        ('1114', 'Deposito hingga 3 Bulan', 'current_asset', NULL, '1110', 'cash'),
        ('1121', 'Piutang Usaha', 'current_asset', 'receivable', '1120', NULL),
        ('1122', 'Cadangan Kerugian Piutang', 'current_asset', 'receivable_allowance', '1120', NULL),
        ('1123', 'Piutang Karyawan', 'current_asset', 'employee_receivable', '1120', NULL),
        ('1124', 'Piutang Lain-lain', 'current_asset', NULL, '1120', NULL),
        ('1131', 'Persediaan Barang Dagang', 'current_asset', 'inventory', '1130', NULL),
        ('1132', 'Persediaan Bahan Baku', 'current_asset', NULL, '1130', NULL),
        ('1133', 'Persediaan Barang dalam Proses', 'current_asset', NULL, '1130', NULL),
        ('1134', 'Persediaan Barang Jadi', 'current_asset', NULL, '1130', NULL),
        ('1141', 'PPN Masukan', 'current_asset', 'vat_in', '1140', NULL),
        ('1142', 'PPh 22 Dibayar Dimuka', 'current_asset', NULL, '1140', NULL),
        ('1143', 'PPh 23 Dibayar Dimuka', 'current_asset', 'withholding_tax_prepaid', '1140', NULL),
        ('1144', 'PPh 25 Dibayar Dimuka', 'current_asset', NULL, '1140', NULL),
        ('1151', 'Sewa Dibayar Dimuka', 'current_asset', NULL, '1150', NULL),
        ('1152', 'Asuransi Dibayar Dimuka', 'current_asset', NULL, '1150', NULL),
        ('1153', 'Uang Muka Pembelian', 'current_asset', 'supplier_advance', '1150', NULL),
        ('1161', 'Investasi Jangka Pendek Lainnya', 'current_asset', NULL, '1160', 'investing'),
        ('1211', 'Tanah', 'non_current_asset', NULL, '1210', NULL),
        ('1212', 'Bangunan', 'non_current_asset', NULL, '1210', NULL),
        ('1213', 'Kendaraan', 'non_current_asset', NULL, '1210', NULL),
        ('1214', 'Mesin dan Peralatan', 'non_current_asset', NULL, '1210', NULL),
        ('1215', 'Inventaris Kantor', 'non_current_asset', NULL, '1210', NULL),
        ('1219', 'Akumulasi Penyusutan', 'non_current_asset', 'accumulated_depreciation', '1210', NULL),
        ('1221', 'Perangkat Lunak dan Lisensi', 'non_current_asset', NULL, '1220', NULL),
        ('1229', 'Akumulasi Amortisasi', 'non_current_asset', 'accumulated_amortization', '1220', NULL),
        ('1231', 'Properti Investasi', 'non_current_asset', NULL, '1230', NULL),
        ('1232', 'Investasi Jangka Panjang', 'non_current_asset', NULL, '1230', NULL),
        ('1233', 'Aset Pajak Tangguhan', 'non_current_asset', NULL, '1230', 'operating'),
        ('2111', 'Utang Usaha', 'current_liability', 'payable', '2110', NULL),
        ('2112', 'Barang Diterima Belum Ditagih', 'current_liability', 'goods_received', '2110', NULL),
        ('2113', 'Beban yang Masih Harus Dibayar', 'current_liability', 'accrued_expense', '2110', NULL),
        ('2114', 'Uang Muka Pelanggan', 'current_liability', 'customer_advance', '2110', NULL),
        ('2115', 'Pendapatan Diterima Dimuka', 'current_liability', 'deferred_revenue', '2110', NULL),
        ('2121', 'PPN Keluaran', 'current_liability', 'vat_out', '2120', NULL),
        ('2122', 'Utang PPh 21', 'current_liability', 'employee_tax_payable', '2120', NULL),
        ('2123', 'Utang PPh 23', 'current_liability', 'withholding_tax_payable', '2120', NULL),
        ('2124', 'Utang PPh 4 Ayat 2', 'current_liability', NULL, '2120', NULL),
        ('2125', 'Utang PPh Badan', 'current_liability', 'income_tax_payable', '2120', NULL),
        ('2131', 'Utang Gaji', 'current_liability', 'salary_payable', '2130', NULL),
        ('2132', 'Utang BPJS', 'current_liability', 'social_security_payable', '2130', NULL),
        ('2141', 'Utang Bank Jangka Pendek', 'current_liability', NULL, '2140', 'financing'),
        ('2142', 'Bagian Lancar Utang Jangka Panjang', 'current_liability', NULL, '2140', 'financing'),
        ('2143', 'Utang Dividen', 'current_liability', NULL, '2140', 'financing'),
        ('2211', 'Utang Bank Jangka Panjang', 'non_current_liability', NULL, '2210', NULL),
        ('2212', 'Liabilitas Sewa', 'non_current_liability', NULL, '2210', NULL),
        ('2221', 'Liabilitas Imbalan Kerja', 'non_current_liability', NULL, '2220', 'operating'),
        ('2222', 'Liabilitas Pajak Tangguhan', 'non_current_liability', NULL, '2220', 'operating'),
        ('3101', 'Modal Disetor', 'equity', NULL, NULL, NULL),
        ('3102', 'Tambahan Modal Disetor', 'equity', NULL, NULL, NULL),
        ('3103', 'Laba Ditahan', 'equity', 'retained_earnings', NULL, NULL),
        ('3104', 'Dividen', 'equity', NULL, NULL, NULL),
        ('3105', 'Prive', 'equity', NULL, NULL, NULL),
        ('3109', 'Saldo Awal', 'equity', 'opening_balance', NULL, NULL),
        ('3201', 'Surplus Revaluasi Aset Tetap', 'other_comprehensive_income', NULL, NULL, 'investing'),
        ('3202', 'Pengukuran Kembali Imbalan Kerja', 'other_comprehensive_income', NULL, NULL, 'operating'),
        ('3203', 'Selisih Kurs Penjabaran', 'other_comprehensive_income', NULL, NULL, 'operating'),
        ('4101', 'Penjualan', 'revenue', 'sales', NULL, NULL),
        ('4102', 'Pendapatan Jasa', 'revenue', 'service_income', NULL, NULL),
        ('4103', 'Diskon Penjualan', 'revenue', 'sales_discount', NULL, NULL),
        ('4104', 'Retur Penjualan', 'revenue', 'sales_return', NULL, NULL),
        ('5101', 'Beban Pokok Penjualan', 'cost_of_sales', 'cost_of_sales', NULL, NULL),
        ('5102', 'Selisih Persediaan', 'cost_of_sales', 'stock_adjustment', NULL, NULL),
        ('6101', 'Beban Gaji', 'operating_expense', 'salary_expense', '6100', NULL),
        ('6102', 'Beban BPJS', 'operating_expense', 'social_security_expense', '6100', NULL),
        ('6103', 'Beban Imbalan Kerja', 'operating_expense', NULL, '6100', NULL),
        ('6201', 'Beban Iklan dan Promosi', 'operating_expense', NULL, '6200', NULL),
        ('6202', 'Beban Pengiriman', 'operating_expense', NULL, '6200', NULL),
        ('6203', 'Komisi dan Biaya Platform', 'operating_expense', NULL, '6200', NULL),
        ('6301', 'Beban Sewa', 'operating_expense', NULL, '6300', NULL),
        ('6302', 'Beban Listrik, Air, dan Internet', 'operating_expense', NULL, '6300', NULL),
        ('6303', 'Beban Perlengkapan', 'operating_expense', NULL, '6300', NULL),
        ('6304', 'Beban Transportasi', 'operating_expense', NULL, '6300', NULL),
        ('6305', 'Beban Pemeliharaan', 'operating_expense', 'maintenance_expense', '6300', NULL),
        ('6306', 'Beban Jasa Profesional', 'operating_expense', NULL, '6300', NULL),
        ('6307', 'Beban Administrasi Bank', 'operating_expense', 'bank_charge', '6300', NULL),
        ('6308', 'Beban Asuransi', 'operating_expense', NULL, '6300', NULL),
        ('6309', 'Beban Kerugian Piutang', 'operating_expense', 'bad_debt_expense', '6300', NULL),
        ('6399', 'Beban Umum Lainnya', 'operating_expense', NULL, '6300', NULL),
        ('6401', 'Beban Penyusutan', 'operating_expense', 'depreciation_expense', '6400', 'investing'),
        ('6402', 'Beban Amortisasi', 'operating_expense', 'amortization_expense', '6400', 'investing'),
        ('7101', 'Laba Pelepasan Aset Tetap', 'other_operating_income', 'asset_disposal_gain', NULL, 'investing'),
        ('7102', 'Laba Selisih Kurs', 'other_operating_income', 'exchange_gain', NULL, NULL),
        ('7109', 'Pendapatan Operasi Lainnya', 'other_operating_income', NULL, NULL, NULL),
        ('7201', 'Rugi Pelepasan Aset Tetap', 'other_operating_expense', 'asset_disposal_loss', NULL, 'investing'),
        ('7202', 'Rugi Selisih Kurs', 'other_operating_expense', 'exchange_loss', NULL, NULL),
        ('7203', 'Selisih Pembulatan', 'other_operating_expense', 'rounding', NULL, NULL),
        ('7209', 'Beban Operasi Lainnya', 'other_operating_expense', NULL, NULL, NULL),
        ('8101', 'Pendapatan Bunga Bank', 'investment_income', 'interest_income', NULL, NULL),
        ('8102', 'Pendapatan Dividen', 'investment_income', NULL, NULL, NULL),
        ('8201', 'Rugi Investasi', 'investment_expense', NULL, NULL, NULL),
        ('8301', 'Beban Bunga Pinjaman', 'finance_cost', 'interest_expense', NULL, NULL),
        ('8302', 'Beban Bunga Sewa', 'finance_cost', NULL, NULL, NULL),
        ('9101', 'Beban Pajak Kini', 'income_tax', 'income_tax', NULL, NULL),
        ('9102', 'Beban Pajak Tangguhan', 'income_tax', NULL, NULL, NULL),
        ('9201', 'Laba Rugi Operasi yang Dihentikan', 'discontinued_operation', NULL, NULL, NULL)
    ), ids AS (SELECT chart.*, gen_random_uuid() AS id FROM chart)
    INSERT INTO ledger_accounts (id, tenant_id, company_id, code, name, category, role, parent_id, cash_flow, heading)
    SELECT i.id, tenant, company, i.code, i.name, i.category, i.role, p.id, i.cash_flow,
           EXISTS (SELECT 1 FROM ids k WHERE k.parent = i.code)
    FROM ids i LEFT JOIN ids p ON p.code = i.parent ORDER BY i.parent NULLS FIRST, i.code;
$$;
-- +goose StatementEnd

-- Companies that exist already: as table owner, look past Row Level Security for a moment.
ALTER TABLE companies NO FORCE ROW LEVEL SECURITY;
SELECT create_ledger(tenant_id, id) FROM companies;
ALTER TABLE companies FORCE ROW LEVEL SECURITY;

SELECT isolate_company(t::regclass)
FROM unnest(ARRAY['ledger_settings', 'ledger_accounts', 'cost_centers', 'journal_drafts', 'number_series', 'journals', 'journal_lines']) t;

-- A trigger, because companies are created in more than one place and none may be without a ledger.
-- +goose StatementBegin
CREATE FUNCTION company_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE before text := coalesce(current_setting('app.company_id', true), '');
BEGIN
    PERFORM set_config('app.company_id', NEW.id::text, true);
    PERFORM create_ledger(NEW.tenant_id, NEW.id);
    PERFORM set_config('app.company_id', before, true);
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER ledger AFTER INSERT ON companies FOR EACH ROW EXECUTE FUNCTION company_ledger();

CREATE VIEW journal_list WITH (security_invoker = true) AS
    SELECT j.*, r.id AS reversed_by
    FROM journals j LEFT JOIN journals r ON r.tenant_id = j.tenant_id AND r.company_id = j.company_id AND r.reverses = j.id;

-- No UPDATE or DELETE on journals: the books only grow.
GRANT SELECT, INSERT ON journals, journal_lines TO erp_app;
GRANT SELECT, INSERT, UPDATE ON ledger_settings, number_series TO erp_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ledger_accounts, cost_centers, journal_drafts TO erp_app;
GRANT SELECT ON journal_list TO erp_app;

-- +goose Down
DROP VIEW journal_list;
DROP TRIGGER ledger ON companies;
DROP TABLE journal_lines, journals, journal_drafts, number_series, cost_centers, ledger_accounts, ledger_settings;
DROP FUNCTION company_ledger(), create_ledger(uuid, uuid), check_period(), check_journal(), check_account_parent();
