-- Staging table for VPC Flow Logs, loaded with COPY.
DROP TABLE IF EXISTS stg_flow, mart_flow_tmp;
CREATE UNLOGGED TABLE stg_flow (
    version        integer,
    account_id     text,
    interface_id   text,
    srcaddr        text,
    dstaddr        text,
    srcport        integer,
    dstport        integer,
    protocol       integer,
    packets        bigint,
    bytes          bigint,
    start          bigint,
    "end"          bigint,
    action         text,
    log_status     text,
    vpc_id         text,
    subnet_id      text,
    instance_id    text,
    tcp_flags      integer,
    type           text,
    pkt_srcaddr    text,
    pkt_dstaddr    text,
    region         text,
    az_id          text,
    flow_direction text,
    traffic_path   integer
);

