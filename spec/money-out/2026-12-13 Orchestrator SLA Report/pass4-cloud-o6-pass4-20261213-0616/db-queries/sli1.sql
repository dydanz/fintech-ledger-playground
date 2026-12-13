-- SLI-1 detail for one window: received -> first attempt, by the decision's first route, and how many waited over 2 s.
select (t.routing->'candidates'->0->>'bank_middleware') first_route, a1.bank_middleware att1_bmw, count(*) n,
  count(*) filter (where a1.created_at - t.created_at > interval '2 s') over2s,
  round((percentile_cont(0.99) within group (order by extract(epoch from (a1.created_at - t.created_at))))::numeric,2) p99_s,
  round(max(extract(epoch from (a1.created_at - t.created_at)))::numeric,2) max_s
from transfers t join attempts a1 on a1.transfer_id=t.transfer_id and a1.attempt_no=1
where t.service_class='instant' and t.created_at between :'f'::timestamptz and :'t'::timestamptz
group by 1,2 order by 3 desc;
