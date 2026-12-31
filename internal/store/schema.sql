-- Two processes may apply this at once. It all runs in one transaction.
select pg_advisory_xact_lock(4337);

create table if not exists meta (
  key   text primary key,
  value text not null
);

-- Hashes of recent blocks, kept to detect reorgs.
create table if not exists blocks (
  number bigint primary key,
  hash   text not null,
  time   timestamptz not null
);

create table if not exists bundles (
  tx_hash      text primary key,
  block_number bigint not null,
  block_hash   text not null,
  block_time   timestamptz not null,
  entry_point  text not null,
  version      text not null,
  bundler      text not null,
  beneficiary  text not null,
  success      boolean not null,
  gas_used     bigint not null,
  gas_price    numeric not null,
  failed_op    int,
  reason       text,
  receipt      jsonb not null
);
-- Place of the transaction in its block, 0 when the receipt was too large to
-- store. The cast reads hex since PostgreSQL 16. "add column if not exists" would
-- lock the table against readers at every start.
do $$ begin
  if not exists (select from pg_attribute where attrelid = 'bundles'::regclass and attname = 'tx_index') then
    alter table bundles add column
      tx_index int generated always as (coalesce((receipt->>'transactionIndex')::int, 0)) stored;
  end if;
end $$;
create index if not exists bundles_block on bundles (block_number desc);

create table if not exists ops (
  tx_hash                  text not null references bundles on delete cascade,
  op_index                 int not null,
  hash                     text,
  sender                   text not null,
  nonce                    numeric not null,
  paymaster                text,
  factory                  text,
  outcome                  text not null,
  reason                   text,
  gas_cost                 numeric,
  gas_used                 numeric,
  validation_gas           bigint,
  paymaster_validation_gas bigint,
  validation_calls         jsonb,
  signature_bytes          int not null,
  log_start                int,
  log_end                  int,
  userop                   jsonb not null,
  standard                 boolean not null, -- hash follows the standard formula
  call                     jsonb, -- what the operation asks its account to do
  verifier                 text,  -- known contract that checked the signature
  scheme                   text,  -- signature scheme it accepted
  primary key (tx_hash, op_index)
);
-- Indexes of earlier versions. Those below replaced them.
drop index if exists ops_hash, ops_sender, ops_paymaster, ops_factory;
create index if not exists ops_hash_first on ops (hash, standard desc, (outcome = 'reverted'));
-- With the outcome: anybody can name an address in a hundred thousand operations
-- that revert, and its role is that of those that did not.
create index if not exists ops_sender_outcome on ops (sender, outcome);
create index if not exists ops_paymaster_outcome on ops (paymaster, outcome);
create index if not exists ops_outcome on ops (outcome);
create index if not exists ops_factory_outcome on ops (factory, outcome);
create index if not exists ops_reason on ops (reason);
create index if not exists ops_size on ops (signature_bytes);
create index if not exists ops_verifier on ops (verifier);
create index if not exists ops_scheme on ops (scheme);
create index if not exists ops_function on ops ((call->>'selector'));
create index if not exists ops_target on ops using gin ((call->'to'));
create index if not exists ops_target_included on ops using gin ((case when outcome in ('success', 'failed') then call->'to' end));
create index if not exists ops_validation on ops using gin (validation_calls jsonb_path_ops);
create index if not exists bundles_time on bundles (block_time);
create index if not exists bundles_bundler on bundles (bundler);
create index if not exists bundles_entry_point on bundles (entry_point, block_number);

-- Every transaction the bundler's wallet signed with its last nonce, written
-- before it is broadcast. The next nonce replaces them.
create table if not exists wallet_txs (
  hash        text primary key,
  sender      text not null,
  nonce       bigint not null,
  raw         bytea not null,
  input       bytea, -- null for a cancellation
  gas         bigint not null,
  max_fee     bigint not null,
  tip         bigint not null,
  ceiling_max bigint not null, -- fees a replacement may not pass
  ceiling_tip bigint not null,
  cancel      boolean not null
);

-- Every transaction that cost the bundler's wallet more than the EntryPoint
-- paid it. The loss limit and the bans are read from the last day.
create table if not exists losses (
  tx_hash text primary key,
  time    timestamptz not null default now(),
  wei     bigint not null,
  blamed  text -- the address at fault for a reverted bundle
);

-- User operations the bundler accepted. A finished one stays for three days.
create table if not exists pool (
  hash        text primary key,
  sender      text not null,
  nonce       numeric not null,
  factory     text,
  paymaster   text,
  max_fee     bigint not null,
  tip         bigint not null,
  valid_until bigint not null, -- unix time, 0 for no limit
  received    timestamptz not null,
  state       text not null,   -- pending, sent, included, failed or dropped
  reason      text,
  updated     timestamptz not null default now(),
  userop      jsonb not null,  -- JSON null once it failed or was dropped
  prefund     bigint not null default 0 -- most it can cost, in wei
);
create unique index if not exists pool_live on pool (sender, nonce) where state in ('pending', 'sent');

-- Operations the sponsor approved, by the nonce each approval is for.
create table if not exists approvals (
  sender text not null,
  nonce  numeric not null,
  cost   bigint not null,      -- most the paymaster can be charged, in wei
  ends   timestamptz not null, -- when the approval does
  primary key (sender, nonce)
);

-- The login of the public web process. It can only read, and not the wallet's
-- transactions, the losses or the approvals.
do $$ begin
  if not exists (select from pg_roles where rolname = 'opermit_web') then
    create role opermit_web login password 'opermit_web';
  end if;
exception when duplicate_object or unique_violation then null; -- made for another database just now
end $$;
grant select on meta, blocks, bundles, ops, pool to opermit_web;
