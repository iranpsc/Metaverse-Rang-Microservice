# Unseen citizen events

All three endpoints use the citizen's existing bearer token.

1. Read the integer `data.unseen_events_count` from `GET /api/auth/me`. When the count is positive, request `GET /api/unseen-events`.
2. Read the list's `data` array. Each item contains a string `id`, a `type`, a localized `title`, and a localized `message`. The order is oldest first, with event ID breaking timestamp ties. Reading the list leaves the queue intact.
3. Call `GET /api/unseen-events/{event_id}` when ready to open the corresponding popup. The response is a single object. The server marks it seen before sending the response, so prefetching it will consume it. A later request for the same detail returns `404`. On a stale list or interrupted request, refresh the list to find the remaining events.

Event times use the project's configured time zone. Level-up events always use Jalali timestamps. For other types, the examples show the same instant as `2024-03-20 01:30:01` in English and `1403/01/01 01:30:01` in Persian. IDs and asset amounts have the same JSON types in both locales. The feature prices represent the transaction price before fees.

## Level-up list example

The score is the threshold of the level reached in the event. Level metadata is looked up by the IDs stored in the event. The image is null if the gem has no PNG. A deleted level is represented with a null slug and score.

```json
{"data":[{"id":"535","type":"level_up","title":"Level up","message":"Congratulations! You advanced from Level 3 to Level 4.","level_slug":"level-4","level_score":4000,"level_gem_png_file":"https://cdn.example.com/level-gems/level-4.png","user_code":"HM-42","reward":{"psc":"1.25","blue":"2","red":"0","yellow":"0","effect":"0","satisfaction":"0"}}]}
```

## Detail examples

The following objects show English responses. For Persian, use the same object shape with the Persian `message` and Jalali `occurred_at` shown in the table.

```json
{"id":"535","type":"level_up","message":"Congratulations! You advanced from Level 3 to Level 4.","occurred_at":"1403/01/01 01:30:01","previous_level":{"id":3,"slug":"level-3"},"new_level":{"id":4,"slug":"level-4"},"gem":{"id":14,"level_id":4,"name":"Emerald","png_file":"https://cdn.example.com/level-gems/level-4.png"}}
```

```json
{"id":"536","type":"feature_sold","message":"Sara bought your feature M-123.","occurred_at":"2024-03-20 01:30:01","feature_id":123,"feature_code":"M-123","price_psc":"210.25","price_irr":"8000000","buyer":{"code":"HM-42","name":"Sara"}}
```

```json
{"id":"537","type":"buy_request_accepted","message":"Reza accepted your request to buy feature M-123.","occurred_at":"2024-03-20 01:30:01","buy_request_id":12,"feature_id":123,"feature_code":"M-123","price_psc":"210.25","price_irr":"8000000","seller":{"code":"HM-43","name":"Reza"}}
```

```json
{"id":"538","type":"dynasty_member_joined","message":"Sara accepted your invitation and joined your dynasty.","occurred_at":"2024-03-20 01:30:01","dynasty_id":21,"dynasty_name":"Reza","member":{"code":"HM-42","name":"Sara"},"relationship":"spouse","reward":{"psc":"5","satisfaction":"1","introduction_profit_increase":"0","accumulated_capital_reserve":"0","data_storage":"0"}}
```

| Type | Persian `message` | Persian `occurred_at` |
|---|---|---|
| `level_up` | تبریک! از سطح «Level 3» به سطح «Level 4» ارتقا یافتید. | `1403/01/01 01:30:01` |
| `feature_sold` | Sara ملک شما با کد M-123 را خرید. | `1403/01/01 01:30:01` |
| `buy_request_accepted` | Reza درخواست خرید شما برای ملک با کد M-123 را پذیرفت. | `1403/01/01 01:30:01` |
| `dynasty_member_joined` | Sara دعوت شما را پذیرفت و به سلسله‌تان پیوست. | `1403/01/01 01:30:01` |

`previous_level` is `null` on the first level assignment. `gem` is `null` when the reached level has no gem. `reward` is `null` when no reward was granted. The dynasty record has no custom name field, so `dynasty_name` carries its owner's display name.

## Rollout

Deploy the levels service with the `GetLevelMetadata` RPC before deploying the auth service that uses it for level-up events. Both the level gem endpoint and unseen-event responses use the levels service's `APP_URL` (falling back to `ADMIN_PANEL_URL`) for relative gem image paths.

Apply the `citizen_unseen_events` migration before deploying the API, Go producers, or Laravel promotion change. Apply the `wallet_mutation_operations` migration before enabling admin promotion rewards. Deploy the commercial service with the wallet mutation ledger and the internal `SettleFeaturePurchase` RPC before deploying the updated marketplace. A marketplace retry with the same parties and amounts reuses the existing settlement if the previous attempt paid the wallets before the sale committed. The queue starts recording new events at deployment.
