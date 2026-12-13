select to_char(date_trunc('minute',t.created_at),'HH24:MI') m, count(*) total,
  count(*) filter (where t.completed_at - t.created_at > interval '60 s') over60,
  count(*) filter (where a1.bank_middleware='bank-middleware-c') att1_c,
  count(*) filter (where a1.bank_middleware='bank-middleware-c' and t.completed_at - t.created_at > interval '60 s') over60_att1_c,
  count(*) filter (where (t.routing->'candidates'->0->>'bank_middleware')='bank-middleware-c') routed_c,
  count(*) filter (where (t.routing->'candidates'->0->>'bank_middleware')='bank-middleware-c' and t.completed_at - t.created_at > interval '60 s') over60_routed_c,
  round(avg(extract(epoch from (a1.created_at - t.created_at)))::numeric,1) avg_s_to_att1,
  round(max(extract(epoch from (a1.created_at - t.created_at)))::numeric,1) max_s_to_att1
from transfers t left join attempts a1 on a1.transfer_id=t.transfer_id and a1.attempt_no=1
where t.service_class='instant' and t.created_at between :'f'::timestamptz and :'t'::timestamptz
group by 1 order by 1;
