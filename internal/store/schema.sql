create table if not exists meta (
  key   text primary key,
  value text not null
);

-- Hashes of recent blocks, kept to detect reorgs.
create table if not exists blocks (
  number bigint primary key,
  hash   text not null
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
  primary key (tx_hash, op_index)
);
create index if not exists ops_hash on ops (hash);
create index if not exists ops_sender on ops (sender);

-- Requests per day and client. A client is a salted hash, not an address.
create table if not exists usage (
  day    date not null,
  client text not null,
  api    boolean not null,
  team   boolean not null,
  hits   bigint not null,
  primary key (day, client, api)
);
