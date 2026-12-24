package readclass

const awsReadsText = `
acm describe-certificate certificate-arn
acm get-account-configuration
acm get-certificate certificate-arn
acm list-certificates certificate-statuses includes max-items next-token page-size sort-by sort-order starting-token
acm list-tags-for-certificate certificate-arn
autoscaling describe-account-limits
autoscaling describe-adjustment-types
autoscaling describe-auto-scaling-groups auto-scaling-group-names filters include-instances max-items max-records next-token no-include-instances page-size starting-token
autoscaling describe-auto-scaling-instances instance-ids max-items max-records next-token page-size starting-token
autoscaling describe-auto-scaling-notification-types
autoscaling describe-instance-refreshes auto-scaling-group-name instance-refresh-ids max-records next-token
autoscaling describe-launch-configurations launch-configuration-names max-items max-records next-token page-size starting-token
autoscaling describe-lifecycle-hook-types
autoscaling describe-lifecycle-hooks auto-scaling-group-name lifecycle-hook-names
autoscaling describe-load-balancer-target-groups auto-scaling-group-name max-items max-records next-token page-size starting-token
autoscaling describe-load-balancers auto-scaling-group-name max-items max-records next-token page-size starting-token
autoscaling describe-metric-collection-types
autoscaling describe-notification-configurations auto-scaling-group-names max-items max-records next-token page-size starting-token
autoscaling describe-policies auto-scaling-group-name max-items max-records next-token page-size policy-names policy-types starting-token
autoscaling describe-scaling-activities activity-ids auto-scaling-group-name filters include-deleted-groups max-items max-records next-token no-include-deleted-groups page-size starting-token
autoscaling describe-scaling-process-types
autoscaling describe-scheduled-actions auto-scaling-group-name end-time max-items max-records next-token page-size scheduled-action-names start-time starting-token
autoscaling describe-tags filters max-items max-records next-token page-size starting-token
autoscaling describe-termination-policy-types
autoscaling describe-traffic-sources auto-scaling-group-name max-records next-token traffic-source-type
autoscaling describe-warm-pool auto-scaling-group-name max-items max-records next-token page-size starting-token
bedrock get-foundation-model model-identifier
bedrock get-foundation-model-availability model-id
bedrock get-imported-model model-identifier
bedrock get-inference-profile inference-profile-identifier
bedrock get-marketplace-model-endpoint endpoint-arn
bedrock get-model-copy-job job-arn
bedrock get-model-import-job job-identifier
bedrock get-model-invocation-logging-configuration
bedrock get-prompt-router prompt-router-arn
bedrock get-provisioned-model-throughput provisioned-model-id
bedrock get-resource-policy resource-arn
bedrock get-use-case-for-model-access
bedrock list-automated-reasoning-policies max-items max-results next-token page-size policy-arn starting-token
bedrock list-automated-reasoning-policy-build-workflows max-items max-results next-token page-size policy-arn starting-token
bedrock list-custom-model-deployments created-after created-before max-items max-results model-arn-equals name-contains next-token page-size sort-by sort-order starting-token status-equals
bedrock list-custom-models base-model-arn-equals creation-time-after creation-time-before foundation-model-arn-equals is-owned max-items max-results model-status name-contains next-token no-is-owned page-size sort-by sort-order starting-token
bedrock list-enforced-guardrails-configuration max-items next-token starting-token
bedrock list-evaluation-jobs application-type-equals creation-time-after creation-time-before max-items max-results name-contains next-token page-size sort-by sort-order starting-token status-equals
bedrock list-foundation-model-agreement-offers model-id offer-type
bedrock list-foundation-models by-customization-type by-inference-type by-output-modality by-provider
bedrock list-guardrails guardrail-identifier max-items max-results next-token page-size starting-token
bedrock list-imported-models creation-time-after creation-time-before max-items max-results name-contains next-token page-size sort-by sort-order starting-token
bedrock list-inference-profiles max-items max-results next-token page-size starting-token type-equals
bedrock list-marketplace-model-endpoints max-items max-results model-source-equals next-token page-size starting-token
bedrock list-model-copy-jobs creation-time-after creation-time-before max-items max-results next-token page-size sort-by sort-order source-account-equals source-model-arn-equals starting-token status-equals target-model-name-contains
bedrock list-model-customization-jobs creation-time-after creation-time-before max-items max-results name-contains next-token page-size sort-by sort-order starting-token status-equals
bedrock list-model-import-jobs creation-time-after creation-time-before max-items max-results name-contains next-token page-size sort-by sort-order starting-token status-equals
bedrock list-prompt-routers max-items max-results next-token page-size starting-token type
bedrock list-provisioned-model-throughputs creation-time-after creation-time-before max-items max-results model-arn-equals name-contains next-token page-size sort-by sort-order starting-token status-equals
bedrock list-tags-for-resource resource-arn
ce describe-cost-category-definition cost-category-arn effective-on
ce get-anomalies date-interval feedback max-items max-results monitor-arn next-page-token page-size starting-token total-impact
ce get-anomaly-monitors max-items max-results monitor-arn-list next-page-token page-size starting-token
ce get-anomaly-subscriptions max-items max-results monitor-arn next-page-token page-size starting-token subscription-arn-list
ce get-approximate-usage-records approximation-dimension granularity services
ce get-commitment-purchase-analysis analysis-id
ce get-cost-and-usage billing-view-arn filter granularity group-by metrics next-page-token time-period
ce get-cost-and-usage-comparisons baseline-time-period billing-view-arn comparison-time-period filter group-by max-items max-results metric-for-comparison next-page-token page-size starting-token
ce get-cost-and-usage-with-resources billing-view-arn filter granularity group-by metrics next-page-token time-period
ce get-cost-categories billing-view-arn cost-category-name filter max-results next-page-token search-string sort-by time-period
ce get-cost-comparison-drivers baseline-time-period billing-view-arn comparison-time-period filter group-by max-items max-results metric-for-comparison next-page-token page-size starting-token
ce get-cost-forecast billing-view-arn filter granularity metric prediction-interval-level time-period
ce get-dimension-values billing-view-arn context dimension filter max-results next-page-token search-string sort-by time-period
ce get-reservation-coverage filter granularity group-by max-results metrics next-page-token sort-by time-period
ce get-reservation-purchase-recommendation account-id account-scope filter lookback-period-in-days max-items next-page-token page-size payment-option service service-specification starting-token term-in-years
ce get-reservation-utilization filter granularity group-by max-results next-page-token sort-by time-period
ce get-rightsizing-recommendation configuration filter max-items next-page-token page-size service starting-token
ce get-savings-plan-purchase-recommendation-details recommendation-detail-id
ce get-savings-plans-coverage filter granularity group-by max-results metrics next-token sort-by time-period
ce get-savings-plans-purchase-recommendation account-scope filter lookback-period-in-days next-page-token page-size payment-option savings-plans-type term-in-years
ce get-savings-plans-utilization filter granularity sort-by time-period
ce get-savings-plans-utilization-details data-type filter max-results next-token sort-by time-period
ce get-tags billing-view-arn filter max-results next-page-token search-string sort-by tag-key time-period
ce get-usage-forecast billing-view-arn filter granularity metric prediction-interval-level time-period
ce list-commitment-purchase-analyses analysis-ids analysis-status max-items next-page-token page-size starting-token
ce list-cost-allocation-tag-backfill-history max-items max-results next-token page-size starting-token
ce list-cost-allocation-tags max-items max-results next-token page-size starting-token status tag-keys type
ce list-cost-category-definitions effective-on max-items max-results next-token page-size starting-token supported-resource-types
ce list-cost-category-resource-associations cost-category-arn max-items max-results next-token page-size starting-token
ce list-savings-plans-purchase-recommendation-generation generation-status max-items next-page-token page-size recommendation-ids starting-token
ce list-tags-for-resource resource-arn
cloudformation describe-account-limits max-items next-token starting-token
cloudformation describe-change-set change-set-name include-property-values max-items next-token no-include-property-values stack-name starting-token
cloudformation describe-change-set-hooks change-set-name logical-resource-id next-token stack-name
cloudformation describe-events change-set-name filters max-items next-token operation-id stack-name starting-token
cloudformation describe-generated-template generated-template-name
cloudformation describe-organizations-access call-as
cloudformation describe-publisher publisher-id
cloudformation describe-resource-scan resource-scan-id
cloudformation describe-stack-drift-detection-status stack-drift-detection-id
cloudformation describe-stack-events max-items next-token stack-name starting-token
cloudformation describe-stack-instance call-as stack-instance-account stack-instance-region stack-set-name
cloudformation describe-stack-refactor stack-refactor-id
cloudformation describe-stack-resource logical-resource-id stack-name
cloudformation describe-stack-resource-drifts max-results next-token stack-name stack-resource-drift-status-filters
cloudformation describe-stack-resources logical-resource-id physical-resource-id stack-name
cloudformation describe-stack-set call-as stack-set-name
cloudformation describe-stack-set-operation call-as operation-id stack-set-name
cloudformation describe-stacks max-items next-token stack-name starting-token
cloudformation describe-type arn public-version-number publisher-id type type-name version-id
cloudformation describe-type-registration registration-token
cloudformation get-generated-template format generated-template-name
cloudformation get-hook-result hook-result-id
cloudformation get-stack-policy stack-name
cloudformation get-template change-set-name stack-name template-stage
cloudformation get-template-summary call-as stack-name stack-set-name template-body template-summary-config template-url
cloudformation list-change-sets max-items next-token stack-name starting-token
cloudformation list-generated-templates max-items max-results next-token page-size starting-token
cloudformation list-hook-results next-token status target-id target-type type-arn
cloudformation list-imports export-name max-items next-token starting-token
cloudformation list-resource-scan-related-resources max-items max-results next-token page-size resource-scan-id resources starting-token
cloudformation list-resource-scan-resources max-items max-results next-token page-size resource-identifier resource-scan-id resource-type-prefix starting-token tag-key tag-value
cloudformation list-resource-scans max-items max-results next-token page-size scan-type-filter starting-token
cloudformation list-stack-instance-resource-drifts call-as max-results next-token operation-id stack-instance-account stack-instance-region stack-instance-resource-drift-statuses stack-set-name
cloudformation list-stack-instances call-as filters max-items max-results next-token page-size stack-instance-account stack-instance-region stack-set-name starting-token
cloudformation list-stack-refactor-actions max-items max-results next-token page-size stack-refactor-id starting-token
cloudformation list-stack-refactors execution-status-filter max-items max-results next-token page-size starting-token
cloudformation list-stack-resources max-items next-token stack-name starting-token
cloudformation list-stack-set-auto-deployment-targets call-as max-results next-token stack-set-name
cloudformation list-stack-set-operation-results call-as filters max-items max-results next-token operation-id page-size stack-set-name starting-token
cloudformation list-stack-set-operations call-as max-items max-results next-token page-size stack-set-name starting-token
cloudformation list-stack-sets call-as max-items max-results next-token page-size starting-token status
cloudformation list-stacks max-items next-token stack-status-filter starting-token
cloudformation list-type-registrations max-results next-token registration-status-filter type type-arn type-name
cloudformation list-type-versions arn deprecated-status max-results next-token publisher-id type type-name
cloudformation list-types deprecated-status filters max-items max-results next-token page-size provisioning-type starting-token type visibility
cloudfront describe-connection-function identifier stage
cloudfront describe-function name stage
cloudfront describe-key-value-store name
cloudfront get-anycast-ip-list id
cloudfront get-cache-policy id
cloudfront get-cache-policy-config id
cloudfront get-cloud-front-origin-access-identity id
cloudfront get-cloud-front-origin-access-identity-config id
cloudfront get-continuous-deployment-policy id
cloudfront get-continuous-deployment-policy-config id
cloudfront get-field-level-encryption id
cloudfront get-field-level-encryption-config id
cloudfront get-field-level-encryption-profile id
cloudfront get-field-level-encryption-profile-config id
cloudfront get-invalidation distribution-id id
cloudfront get-invalidation-for-distribution-tenant distribution-tenant-id id
cloudfront get-key-group id
cloudfront get-key-group-config id
cloudfront get-managed-certificate-details identifier
cloudfront get-monitoring-subscription distribution-id
cloudfront get-origin-access-control id
cloudfront get-origin-access-control-config id
cloudfront get-origin-request-policy id
cloudfront get-origin-request-policy-config id
cloudfront get-public-key id
cloudfront get-public-key-config id
cloudfront get-realtime-log-config arn name
cloudfront get-resource-policy resource-arn
cloudfront get-response-headers-policy id
cloudfront get-response-headers-policy-config id
cloudfront get-streaming-distribution id
cloudfront get-streaming-distribution-config id
cloudfront get-trust-store identifier
cloudfront get-vpc-origin id
cloudfront list-anycast-ip-lists marker max-items
cloudfront list-cache-policies marker max-items type
cloudfront list-cloud-front-origin-access-identities marker max-items page-size starting-token
cloudfront list-conflicting-aliases alias distribution-id marker max-items
cloudfront list-connection-functions marker max-items page-size stage starting-token
cloudfront list-connection-groups association-filter marker max-items page-size starting-token
cloudfront list-continuous-deployment-policies marker max-items
cloudfront list-distribution-tenants association-filter marker max-items page-size starting-token
cloudfront list-distribution-tenants-by-customization certificate-arn marker max-items page-size starting-token web-acl-arn
cloudfront list-domain-conflicts domain domain-control-validation-resource marker max-items page-size starting-token
cloudfront list-field-level-encryption-configs marker max-items
cloudfront list-field-level-encryption-profiles marker max-items
cloudfront list-invalidations distribution-id marker max-items page-size starting-token
cloudfront list-invalidations-for-distribution-tenant id marker max-items page-size starting-token
cloudfront list-key-groups marker max-items
cloudfront list-key-value-stores marker max-items page-size starting-token status
cloudfront list-origin-access-controls marker max-items page-size starting-token
cloudfront list-origin-request-policies marker max-items type
cloudfront list-public-keys marker max-items page-size starting-token
cloudfront list-realtime-log-configs marker max-items
cloudfront list-response-headers-policies marker max-items type
cloudfront list-streaming-distributions marker max-items page-size starting-token
cloudfront list-tags-for-resource resource
cloudfront list-trust-stores marker max-items page-size starting-token
cloudfront list-vpc-origins marker max-items
cloudtrail describe-query event-data-store event-data-store-owner-account-id query-alias query-id refresh-id
cloudtrail describe-trails include-shadow-trails no-include-shadow-trails trail-name-list
cloudtrail get-channel channel
cloudtrail get-dashboard dashboard-id
cloudtrail get-event-configuration event-data-store trail-name
cloudtrail get-event-data-store event-data-store
cloudtrail get-event-selectors trail-name
cloudtrail get-import import-id
cloudtrail get-insight-selectors event-data-store trail-name
cloudtrail get-query-results event-data-store event-data-store-owner-account-id max-query-results next-token query-id
cloudtrail get-resource-policy resource-arn
cloudtrail get-trail name
cloudtrail get-trail-status name
cloudtrail list-channels max-results next-token
cloudtrail list-dashboards max-results name-prefix next-token type
cloudtrail list-event-data-stores max-results next-token
cloudtrail list-import-failures import-id max-items max-results next-token page-size starting-token
cloudtrail list-imports destination import-status max-items max-results next-token page-size starting-token
cloudtrail list-insights-data data-type dimensions end-time insight-source max-items max-results next-token page-size start-time starting-token
cloudtrail list-insights-metric-data data-type end-time error-code event-name event-source insight-type max-results next-token period start-time trail-name
cloudtrail list-public-keys end-time max-items next-token start-time starting-token
cloudtrail list-queries end-time event-data-store max-results next-token query-status start-time
cloudtrail list-tags max-items next-token resource-id-list starting-token
cloudtrail list-trails max-items next-token starting-token
cloudwatch describe-alarm-contributors alarm-name next-token
cloudwatch describe-alarm-history alarm-contributor-id alarm-name alarm-types end-date history-item-type max-items max-records next-token page-size scan-by start-date starting-token
cloudwatch describe-alarms action-prefix alarm-name-prefix alarm-names alarm-types children-of-alarm-name max-items max-records next-token page-size parents-of-alarm-name starting-token state-value
cloudwatch describe-alarms-for-metric dimensions extended-statistic metric-name namespace period statistic unit
cloudwatch describe-anomaly-detectors anomaly-detector-types dimensions max-items max-results metric-name namespace next-token page-size starting-token
cloudwatch describe-insight-rules max-results next-token
cloudwatch get-alarm-mute-rule alarm-mute-rule-name
cloudwatch get-dashboard dashboard-name
cloudwatch get-insight-rule-report end-time max-contributor-count metrics order-by period rule-name start-time
cloudwatch get-metric-data end-time label-options max-datapoints max-items metric-data-queries next-token page-size scan-by start-time starting-token
cloudwatch get-metric-statistics dimensions end-time extended-statistics metric-name namespace period start-time statistics unit
cloudwatch get-metric-stream name
cloudwatch get-metric-widget-image metric-widget output-format
cloudwatch get-o-tel-enrichment
cloudwatch list-alarm-mute-rules alarm-name max-items max-records next-token page-size starting-token statuses
cloudwatch list-dashboards dashboard-name-prefix max-items next-token starting-token
cloudwatch list-managed-insight-rules max-results next-token resource-arn
cloudwatch list-metric-streams max-results next-token
cloudwatch list-metrics dimensions include-linked-accounts max-items metric-name namespace next-token no-include-linked-accounts owning-account recently-active starting-token
cloudwatch list-tags-for-resource resource-arn
dynamodb describe-backup backup-arn
dynamodb describe-continuous-backups table-name
dynamodb describe-contributor-insights index-name table-name
dynamodb describe-endpoints
dynamodb describe-global-table global-table-name
dynamodb describe-global-table-settings global-table-name
dynamodb describe-import import-arn
dynamodb describe-kinesis-streaming-destination table-name
dynamodb describe-limits
dynamodb describe-table table-name
dynamodb describe-table-replica-auto-scaling table-name
dynamodb describe-time-to-live table-name
dynamodb list-backups backup-type exclusive-start-backup-arn limit max-items page-size starting-token table-name time-range-lower-bound time-range-upper-bound
dynamodb list-contributor-insights max-results next-token table-name
dynamodb list-global-tables exclusive-start-global-table-name limit region-name
dynamodb list-imports next-token page-size table-arn
dynamodb list-tables exclusive-start-table-name limit max-items page-size starting-token
dynamodb list-tags-of-resource max-items next-token resource-arn starting-token
ec2 describe-account-attributes attribute-names dry-run no-dry-run
ec2 describe-address-transfers allocation-ids dry-run max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-addresses allocation-ids dry-run filters no-dry-run public-ips
ec2 describe-addresses-attribute allocation-ids attribute dry-run max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-aggregate-id-format dry-run no-dry-run
ec2 describe-availability-zones all-availability-zones dry-run filters no-all-availability-zones no-dry-run zone-ids zone-names
ec2 describe-aws-network-performance-metric-subscriptions dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-byoip-cidrs dry-run max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-capacity-block-extension-history capacity-reservation-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-capacity-block-extension-offerings capacity-block-extension-duration-hours capacity-reservation-id dry-run max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-capacity-block-offerings all-availability-zones capacity-duration-hours dry-run end-date-range instance-count instance-type max-items max-results next-token no-all-availability-zones no-dry-run page-size start-date-range starting-token ultraserver-count ultraserver-type
ec2 describe-capacity-block-status capacity-block-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-capacity-blocks capacity-block-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-capacity-reservation-billing-requests capacity-reservation-ids dry-run filters max-items max-results next-token no-dry-run page-size role starting-token
ec2 describe-capacity-reservation-fleets capacity-reservation-fleet-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-capacity-reservation-topology capacity-reservation-ids dry-run filters max-results next-token no-dry-run
ec2 describe-capacity-reservations capacity-reservation-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-carrier-gateways carrier-gateway-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-classic-link-instances dry-run filters instance-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-client-vpn-connections client-vpn-endpoint-id dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-client-vpn-endpoints client-vpn-endpoint-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-client-vpn-routes client-vpn-endpoint-id dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-client-vpn-target-networks association-ids client-vpn-endpoint-id dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-coip-pools dry-run filters max-items max-results next-token no-dry-run page-size pool-ids starting-token
ec2 describe-customer-gateways customer-gateway-ids dry-run filters no-dry-run
ec2 describe-declarative-policies-reports dry-run max-results next-token no-dry-run report-ids
ec2 describe-dhcp-options dhcp-options-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-egress-only-internet-gateways dry-run egress-only-internet-gateway-ids filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-elastic-gpus dry-run elastic-gpu-ids filters max-results next-token no-dry-run
ec2 describe-fast-launch-images dry-run filters image-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-fast-snapshot-restores dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-fleet-history dry-run event-type fleet-id max-results next-token no-dry-run start-time
ec2 describe-fleet-instances dry-run filters fleet-id max-results next-token no-dry-run
ec2 describe-fleets dry-run filters fleet-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-flow-logs dry-run filter flow-log-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-fpga-image-attribute attribute dry-run fpga-image-id no-dry-run
ec2 describe-fpga-images dry-run filters fpga-image-ids max-items max-results next-token no-dry-run owners page-size starting-token
ec2 describe-host-reservation-offerings filter max-duration max-items max-results min-duration next-token offering-id page-size starting-token
ec2 describe-host-reservations filter host-reservation-id-set max-items max-results next-token page-size starting-token
ec2 describe-hosts filter host-ids max-items max-results next-token page-size starting-token
ec2 describe-iam-instance-profile-associations association-ids filters max-items max-results next-token page-size starting-token
ec2 describe-id-format resource
ec2 describe-identity-id-format principal-arn resource
ec2 describe-image-attribute attribute dry-run image-id no-dry-run
ec2 describe-image-references dry-run image-ids include-all-resource-types max-items max-results next-token no-dry-run no-include-all-resource-types page-size resource-types starting-token
ec2 describe-image-usage-report-entries dry-run filters image-ids max-items max-results next-token no-dry-run page-size report-ids starting-token
ec2 describe-image-usage-reports dry-run filters image-ids max-items max-results next-token no-dry-run page-size report-ids starting-token
ec2 describe-images dry-run executable-users filters image-ids include-deprecated include-disabled max-items max-results next-token no-dry-run no-include-deprecated no-include-disabled owners page-size starting-token
ec2 describe-instance-connect-endpoints dry-run filters instance-connect-endpoint-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-instance-credit-specifications dry-run filters instance-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-instance-event-notification-attributes dry-run no-dry-run
ec2 describe-instance-event-windows dry-run filters instance-event-window-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-instance-image-metadata dry-run filters instance-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-instance-status dry-run filters include-all-instances instance-ids max-items max-results next-token no-dry-run no-include-all-instances page-size starting-token
ec2 describe-instance-topology dry-run filters group-names instance-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-instance-type-offerings dry-run filters location-type max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-instance-types dry-run filters instance-types max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-instances dry-run filters instance-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-internet-gateways dry-run filters internet-gateway-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipam-byoasn dry-run max-results next-token no-dry-run
ec2 describe-ipam-policies dry-run filters ipam-policy-ids max-results next-token no-dry-run
ec2 describe-ipam-pools dry-run filters ipam-pool-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipam-prefix-list-resolver-targets dry-run filters ipam-prefix-list-resolver-id ipam-prefix-list-resolver-target-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipam-prefix-list-resolvers dry-run filters ipam-prefix-list-resolver-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipam-resource-discoveries dry-run filters ipam-resource-discovery-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipam-resource-discovery-associations dry-run filters ipam-resource-discovery-association-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipam-scopes dry-run filters ipam-scope-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipams dry-run filters ipam-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-ipv6-pools dry-run filters max-items max-results next-token no-dry-run page-size pool-ids starting-token
ec2 describe-key-pairs dry-run filters include-public-key key-names key-pair-ids no-dry-run no-include-public-key
ec2 describe-launch-templates dry-run filters launch-template-ids launch-template-names max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-local-gateway-route-table-virtual-interface-group-associations dry-run filters local-gateway-route-table-virtual-interface-group-association-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-local-gateway-route-table-vpc-associations dry-run filters local-gateway-route-table-vpc-association-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-local-gateway-route-tables dry-run filters local-gateway-route-table-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-local-gateway-virtual-interface-groups dry-run filters local-gateway-virtual-interface-group-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-local-gateway-virtual-interfaces dry-run filters local-gateway-virtual-interface-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-local-gateways dry-run filters local-gateway-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-locked-snapshots dry-run filters max-results next-token no-dry-run snapshot-ids
ec2 describe-mac-hosts filters host-ids max-items max-results next-token page-size starting-token
ec2 describe-mac-modification-tasks dry-run filters mac-modification-task-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-managed-prefix-lists dry-run filters max-items max-results next-token no-dry-run page-size prefix-list-ids starting-token
ec2 describe-moving-addresses dry-run filters max-items max-results next-token no-dry-run page-size public-ips starting-token
ec2 describe-nat-gateways dry-run filter max-items max-results nat-gateway-ids next-token no-dry-run page-size starting-token
ec2 describe-network-acls dry-run filters max-items max-results network-acl-ids next-token no-dry-run page-size starting-token
ec2 describe-network-insights-access-scope-analyses analysis-start-time-begin analysis-start-time-end dry-run filters max-items max-results network-insights-access-scope-analysis-ids network-insights-access-scope-id next-token no-dry-run page-size starting-token
ec2 describe-network-insights-access-scopes dry-run filters max-items max-results network-insights-access-scope-ids next-token no-dry-run page-size starting-token
ec2 describe-network-insights-analyses analysis-end-time analysis-start-time dry-run filters max-items max-results network-insights-analysis-ids network-insights-path-id next-token no-dry-run page-size starting-token
ec2 describe-network-insights-paths dry-run filters max-items max-results network-insights-path-ids next-token no-dry-run page-size starting-token
ec2 describe-network-interface-attribute attribute dry-run network-interface-id no-dry-run
ec2 describe-network-interface-permissions filters max-items max-results network-interface-permission-ids next-token page-size starting-token
ec2 describe-network-interfaces dry-run filters max-items max-results network-interface-ids next-token no-dry-run page-size starting-token
ec2 describe-outpost-lags dry-run filters max-results next-token no-dry-run outpost-lag-ids
ec2 describe-placement-groups dry-run filters group-ids group-names no-dry-run
ec2 describe-prefix-lists dry-run filters max-items max-results next-token no-dry-run page-size prefix-list-ids starting-token
ec2 describe-principal-id-format dry-run max-items max-results next-token no-dry-run page-size resources starting-token
ec2 describe-public-ipv4-pools filters max-items max-results next-token page-size pool-ids starting-token
ec2 describe-regions all-regions dry-run filters no-all-regions no-dry-run region-names
ec2 describe-replace-root-volume-tasks dry-run filters max-items max-results next-token no-dry-run page-size replace-root-volume-task-ids starting-token
ec2 describe-reserved-instances dry-run filters no-dry-run offering-class offering-type reserved-instances-ids
ec2 describe-reserved-instances-listings filters reserved-instances-id reserved-instances-listing-id
ec2 describe-reserved-instances-modifications filters max-items next-token reserved-instances-modification-ids starting-token
ec2 describe-reserved-instances-offerings availability-zone availability-zone-id dry-run filters include-marketplace instance-tenancy instance-type max-duration max-instance-count max-items max-results min-duration next-token no-dry-run no-include-marketplace offering-class offering-type page-size product-description reserved-instances-offering-ids starting-token
ec2 describe-route-server-endpoints dry-run filters max-items max-results next-token no-dry-run page-size route-server-endpoint-ids starting-token
ec2 describe-route-server-peers dry-run filters max-items max-results next-token no-dry-run page-size route-server-peer-ids starting-token
ec2 describe-route-servers dry-run filters max-items max-results next-token no-dry-run page-size route-server-ids starting-token
ec2 describe-route-tables dry-run filters max-items max-results next-token no-dry-run page-size route-table-ids starting-token
ec2 describe-scheduled-instance-availability dry-run filters first-slot-start-time-range max-items max-results max-slot-duration-in-hours min-slot-duration-in-hours next-token no-dry-run page-size recurrence starting-token
ec2 describe-scheduled-instances dry-run filters max-items max-results next-token no-dry-run page-size scheduled-instance-ids slot-start-time-range starting-token
ec2 describe-secondary-interfaces dry-run filters max-items max-results next-token no-dry-run page-size secondary-interface-ids starting-token
ec2 describe-secondary-networks dry-run filters max-items max-results next-token no-dry-run page-size secondary-network-ids starting-token
ec2 describe-secondary-subnets dry-run filters max-items max-results next-token no-dry-run page-size secondary-subnet-ids starting-token
ec2 describe-security-group-references dry-run group-id no-dry-run
ec2 describe-security-group-rules dry-run filters max-items max-results next-token no-dry-run page-size security-group-rule-ids starting-token
ec2 describe-security-group-vpc-associations dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-security-groups dry-run filters group-ids group-names max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-service-link-virtual-interfaces dry-run filters max-results next-token no-dry-run service-link-virtual-interface-ids
ec2 describe-snapshot-attribute attribute dry-run no-dry-run snapshot-id
ec2 describe-snapshot-tier-status dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-snapshots dry-run filters max-items max-results next-token no-dry-run owner-ids page-size restorable-by-user-ids snapshot-ids starting-token
ec2 describe-spot-datafeed-subscription dry-run no-dry-run
ec2 describe-spot-fleet-instances dry-run max-items max-results next-token no-dry-run page-size spot-fleet-request-id starting-token
ec2 describe-spot-fleet-request-history dry-run event-type max-results next-token no-dry-run spot-fleet-request-id start-time
ec2 describe-spot-price-history availability-zone availability-zone-id dry-run end-time filters instance-types max-items max-results next-token no-dry-run page-size product-descriptions start-time starting-token
ec2 describe-stale-security-groups dry-run max-items max-results next-token no-dry-run page-size starting-token vpc-id
ec2 describe-store-image-tasks dry-run filters image-ids max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-subnets dry-run filters max-items max-results next-token no-dry-run page-size starting-token subnet-ids
ec2 describe-tags dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-traffic-mirror-filter-rules dry-run filters max-results next-token no-dry-run traffic-mirror-filter-id traffic-mirror-filter-rule-ids
ec2 describe-traffic-mirror-filters dry-run filters max-items max-results next-token no-dry-run page-size starting-token traffic-mirror-filter-ids
ec2 describe-traffic-mirror-targets dry-run filters max-items max-results next-token no-dry-run page-size starting-token traffic-mirror-target-ids
ec2 describe-transit-gateway-attachments dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-attachment-ids
ec2 describe-transit-gateway-connect-peers dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-connect-peer-ids
ec2 describe-transit-gateway-connects dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-attachment-ids
ec2 describe-transit-gateway-metering-policies dry-run filters max-results next-token no-dry-run transit-gateway-metering-policy-ids
ec2 describe-transit-gateway-multicast-domains dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-multicast-domain-ids
ec2 describe-transit-gateway-peering-attachments dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-attachment-ids
ec2 describe-transit-gateway-policy-tables dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-policy-table-ids
ec2 describe-transit-gateway-route-table-announcements dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-route-table-announcement-ids
ec2 describe-transit-gateway-route-tables dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-route-table-ids
ec2 describe-transit-gateway-vpc-attachments dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-attachment-ids
ec2 describe-transit-gateways dry-run filters max-items max-results next-token no-dry-run page-size starting-token transit-gateway-ids
ec2 describe-trunk-interface-associations association-ids dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-verified-access-endpoints dry-run filters max-items max-results next-token no-dry-run page-size starting-token verified-access-endpoint-ids verified-access-group-id verified-access-instance-id
ec2 describe-verified-access-groups dry-run filters max-items max-results next-token no-dry-run page-size starting-token verified-access-group-ids verified-access-instance-id
ec2 describe-verified-access-instance-logging-configurations dry-run filters max-items max-results next-token no-dry-run page-size starting-token verified-access-instance-ids
ec2 describe-verified-access-instances dry-run filters max-items max-results next-token no-dry-run page-size starting-token verified-access-instance-ids
ec2 describe-volume-attribute attribute dry-run no-dry-run volume-id
ec2 describe-volume-status dry-run filters max-items max-results next-token no-dry-run page-size starting-token volume-ids
ec2 describe-volumes dry-run filters max-items max-results next-token no-dry-run page-size starting-token volume-ids
ec2 describe-volumes-modifications dry-run filters max-items max-results next-token no-dry-run page-size starting-token volume-ids
ec2 describe-vpc-attribute attribute dry-run no-dry-run vpc-id
ec2 describe-vpc-block-public-access-exclusions dry-run exclusion-ids filters max-results next-token no-dry-run
ec2 describe-vpc-block-public-access-options dry-run no-dry-run
ec2 describe-vpc-classic-link dry-run filters no-dry-run vpc-ids
ec2 describe-vpc-classic-link-dns-support max-items max-results next-token page-size starting-token vpc-ids
ec2 describe-vpc-encryption-controls dry-run filters max-results next-token no-dry-run vpc-encryption-control-ids vpc-ids
ec2 describe-vpc-endpoint-associations dry-run filters max-results next-token no-dry-run vpc-endpoint-ids
ec2 describe-vpc-endpoint-connection-notifications connection-notification-id dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-vpc-endpoint-connections dry-run filters max-items max-results next-token no-dry-run page-size starting-token
ec2 describe-vpc-endpoint-service-configurations dry-run filters max-items max-results next-token no-dry-run page-size service-ids starting-token
ec2 describe-vpc-endpoint-service-permissions dry-run filters max-items max-results next-token no-dry-run page-size service-id starting-token
ec2 describe-vpc-endpoint-services dry-run filters max-items max-results next-token no-dry-run page-size service-names service-regions starting-token
ec2 describe-vpc-endpoints dry-run filters max-items max-results next-token no-dry-run page-size starting-token vpc-endpoint-ids
ec2 describe-vpc-peering-connections dry-run filters max-items max-results next-token no-dry-run page-size starting-token vpc-peering-connection-ids
ec2 describe-vpcs dry-run filters max-items max-results next-token no-dry-run page-size starting-token vpc-ids
ec2 describe-vpn-concentrators dry-run filters max-items max-results next-token no-dry-run page-size starting-token vpn-concentrator-ids
ec2 describe-vpn-gateways dry-run filters no-dry-run vpn-gateway-ids
ecr batch-get-image accepted-media-types image-ids registry-id repository-name
ecr describe-image-replication-status image-id registry-id repository-name
ecr describe-image-scan-findings image-id max-items max-results next-token page-size registry-id repository-name starting-token
ecr describe-image-signing-status image-id registry-id repository-name
ecr describe-images filter image-ids max-items max-results next-token page-size registry-id repository-name starting-token
ecr describe-pull-through-cache-rules ecr-repository-prefixes max-items max-results next-token page-size registry-id starting-token
ecr describe-registry
ecr describe-repositories max-items max-results next-token page-size registry-id repository-names starting-token
ecr describe-repository-creation-templates max-items max-results next-token page-size prefixes starting-token
ecr get-download-url-for-layer layer-digest registry-id repository-name
ecr list-image-referrers filter max-results next-token registry-id repository-name subject-id
ecr list-images filter max-items max-results next-token page-size registry-id repository-name starting-token
ecr list-pull-time-update-exclusions max-results next-token
ecr list-tags-for-resource resource-arn
ecs describe-capacity-providers capacity-providers cluster include max-results next-token
ecs describe-clusters clusters include
ecs describe-container-instances cluster container-instances include
ecs describe-daemon daemon-arn
ecs describe-daemon-deployments daemon-deployment-arns
ecs describe-daemon-revisions daemon-revision-arns
ecs describe-service-deployments service-deployment-arns
ecs describe-services cluster include services
ecs describe-task-sets cluster include service task-sets
ecs list-account-settings effective-settings max-items max-results name next-token no-effective-settings page-size principal-arn starting-token value
ecs list-attributes attribute-name attribute-value cluster max-items max-results next-token page-size starting-token target-type
ecs list-clusters max-items max-results next-token page-size starting-token
ecs list-container-instances cluster filter max-items max-results next-token page-size starting-token status
ecs list-daemon-deployments created-at daemon-arn max-results next-token status
ecs list-daemon-task-definitions family family-prefix max-results next-token revision sort status
ecs list-daemons capacity-provider-arns cluster-arn max-results next-token
ecs list-service-deployments cluster created-at max-results next-token service status
ecs list-services cluster launch-type max-items max-results next-token page-size resource-management-type scheduling-strategy starting-token
ecs list-services-by-namespace max-items max-results namespace next-token page-size starting-token
ecs list-tags-for-resource resource-arn
ecs list-task-definition-families family-prefix max-items max-results next-token page-size starting-token status
ecs list-task-definitions family-prefix max-items max-results next-token page-size sort starting-token status
ecs list-tasks cluster container-instance daemon-name desired-status family launch-type max-items max-results next-token page-size service-name started-by starting-token
eks describe-access-entry cluster-name principal-arn
eks describe-addon addon-name cluster-name
eks describe-addon-configuration addon-name addon-version
eks describe-addon-versions addon-name kubernetes-version max-items max-results next-token owners page-size publishers starting-token types
eks describe-capability capability-name cluster-name
eks describe-cluster name
eks describe-cluster-versions cluster-type cluster-versions default-only include-all max-items max-results next-token no-default-only no-include-all page-size starting-token status version-status
eks describe-fargate-profile cluster-name fargate-profile-name
eks describe-identity-provider-config cluster-name identity-provider-config
eks describe-insight cluster-name id
eks describe-insights-refresh cluster-name
eks describe-nodegroup cluster-name nodegroup-name
eks describe-pod-identity-association association-id cluster-name
eks describe-update addon-name capability-name name nodegroup-name update-id
eks list-access-entries associated-policy-arn cluster-name max-items max-results next-token page-size starting-token
eks list-access-policies max-items max-results next-token page-size starting-token
eks list-addons cluster-name max-items max-results next-token page-size starting-token
eks list-associated-access-policies cluster-name max-items max-results next-token page-size principal-arn starting-token
eks list-capabilities cluster-name max-items max-results next-token page-size starting-token
eks list-clusters include max-items max-results next-token page-size starting-token
eks list-fargate-profiles cluster-name max-items max-results next-token page-size starting-token
eks list-identity-provider-configs cluster-name max-items max-results next-token page-size starting-token
eks list-insights cluster-name filter max-items max-results next-token page-size starting-token
eks list-nodegroups cluster-name max-items max-results next-token page-size starting-token
eks list-pod-identity-associations cluster-name max-items max-results namespace next-token page-size service-account starting-token
eks list-tags-for-resource resource-arn
eks list-updates addon-name capability-name max-items max-results name next-token nodegroup-name page-size starting-token
elasticache describe-cache-clusters cache-cluster-id marker max-items max-records no-show-cache-clusters-not-in-replication-groups no-show-cache-node-info page-size show-cache-clusters-not-in-replication-groups show-cache-node-info starting-token
elasticache describe-cache-engine-versions cache-parameter-group-family default-only engine engine-version marker max-items max-records no-default-only page-size starting-token
elasticache describe-cache-parameter-groups cache-parameter-group-name marker max-items max-records page-size starting-token
elasticache describe-cache-parameters cache-parameter-group-name marker max-items max-records page-size source starting-token
elasticache describe-cache-security-groups cache-security-group-name marker max-items max-records page-size starting-token
elasticache describe-cache-subnet-groups cache-subnet-group-name marker max-items max-records page-size starting-token
elasticache describe-engine-default-parameters cache-parameter-group-family marker max-items max-records page-size starting-token
elasticache describe-events duration end-time marker max-items max-records page-size source-identifier source-type start-time starting-token
elasticache describe-global-replication-groups global-replication-group-id marker max-items max-records no-show-member-info page-size show-member-info starting-token
elasticache describe-replication-groups marker max-items max-records page-size replication-group-id starting-token
elasticache describe-reserved-cache-nodes cache-node-type duration marker max-items max-records offering-type page-size product-description reserved-cache-node-id reserved-cache-nodes-offering-id starting-token
elasticache describe-reserved-cache-nodes-offerings cache-node-type duration marker max-items max-records offering-type page-size product-description reserved-cache-nodes-offering-id starting-token
elasticache describe-serverless-cache-snapshots max-items max-results next-token page-size serverless-cache-name serverless-cache-snapshot-name snapshot-type starting-token
elasticache describe-serverless-caches max-items max-results next-token page-size serverless-cache-name starting-token
elasticache describe-service-updates marker max-items max-records page-size service-update-name service-update-status starting-token
elasticache describe-snapshots cache-cluster-id marker max-items max-records no-show-node-group-config page-size replication-group-id show-node-group-config snapshot-name snapshot-source starting-token
elasticache describe-update-actions cache-cluster-ids engine marker max-items max-records no-show-node-level-update-status page-size replication-group-ids service-update-name service-update-status service-update-time-range show-node-level-update-status starting-token update-action-status
elasticache describe-user-groups marker max-items max-records page-size starting-token user-group-id
elasticache describe-users engine filters marker max-items max-records page-size starting-token user-id
elasticache list-allowed-node-type-modifications cache-cluster-id replication-group-id
elasticache list-tags-for-resource resource-name
elb describe-account-limits marker max-items page-size starting-token
elb describe-instance-health instances load-balancer-name
elb describe-load-balancer-attributes load-balancer-name
elb describe-load-balancer-policies load-balancer-name policy-names
elb describe-load-balancer-policy-types policy-type-names
elb describe-load-balancers load-balancer-names marker max-items page-size starting-token
elb describe-tags load-balancer-names
elbv2 describe-account-limits marker max-items page-size starting-token
elbv2 describe-capacity-reservation load-balancer-arn
elbv2 describe-listener-attributes listener-arn
elbv2 describe-listener-certificates listener-arn marker max-items page-size starting-token
elbv2 describe-load-balancer-attributes load-balancer-arn
elbv2 describe-load-balancers load-balancer-arns marker max-items names page-size starting-token
elbv2 describe-ssl-policies load-balancer-type marker max-items names page-size starting-token
elbv2 describe-tags resource-arns
elbv2 describe-target-group-attributes target-group-arn
elbv2 describe-target-groups load-balancer-arn marker max-items names page-size starting-token target-group-arns
elbv2 describe-target-health include target-group-arn targets
elbv2 describe-trust-store-associations marker max-items page-size starting-token trust-store-arn
elbv2 describe-trust-store-revocations marker max-items page-size revocation-ids starting-token trust-store-arn
elbv2 describe-trust-stores marker max-items names page-size starting-token trust-store-arns
guardduty describe-malware-scans detector-id filter-criteria max-items max-results next-token page-size sort-criteria starting-token
guardduty describe-organization-configuration detector-id max-results next-token
guardduty describe-publishing-destination destination-id detector-id
guardduty get-administrator-account detector-id
guardduty get-coverage-statistics detector-id filter-criteria statistics-type
guardduty get-detector detector-id
guardduty get-filter detector-id filter-name
guardduty get-findings detector-id finding-ids sort-criteria
guardduty get-findings-statistics detector-id finding-criteria finding-statistic-types group-by max-results order-by
guardduty get-invitations-count
guardduty get-ip-set detector-id ip-set-id
guardduty get-malware-protection-plan malware-protection-plan-id
guardduty get-malware-scan scan-id
guardduty get-malware-scan-settings detector-id
guardduty get-master-account detector-id
guardduty get-member-detectors account-ids detector-id
guardduty get-members account-ids detector-id
guardduty get-organization-statistics
guardduty get-remaining-free-trial-days account-ids detector-id
guardduty get-threat-entity-set detector-id threat-entity-set-id
guardduty get-threat-intel-set detector-id threat-intel-set-id
guardduty get-trusted-entity-set detector-id trusted-entity-set-id
guardduty get-usage-statistics detector-id max-results next-token unit usage-criteria usage-statistic-type
guardduty list-coverage detector-id filter-criteria max-items max-results next-token page-size sort-criteria starting-token
guardduty list-detectors max-items max-results next-token page-size starting-token
guardduty list-filters detector-id max-items max-results next-token page-size starting-token
guardduty list-findings detector-id finding-criteria max-items max-results next-token page-size sort-criteria starting-token
guardduty list-invitations max-items max-results next-token page-size starting-token
guardduty list-ip-sets detector-id max-items max-results next-token page-size starting-token
guardduty list-malware-protection-plans next-token
guardduty list-malware-scans filter-criteria max-items max-results next-token page-size sort-criteria starting-token
guardduty list-members detector-id max-items max-results next-token only-associated page-size starting-token
guardduty list-organization-admin-accounts max-items max-results next-token page-size starting-token
guardduty list-publishing-destinations detector-id max-results next-token
guardduty list-tags-for-resource resource-arn
guardduty list-threat-entity-sets detector-id max-items max-results next-token page-size starting-token
guardduty list-threat-intel-sets detector-id max-items max-results next-token page-size starting-token
guardduty list-trusted-entity-sets detector-id max-items max-results next-token page-size starting-token
iam get-access-key-last-used access-key-id
iam get-account-summary
iam get-context-keys-for-custom-policy policy-input-list
iam get-context-keys-for-principal-policy policy-input-list policy-source-arn
iam get-delegation-request delegation-permission-check delegation-request-id no-delegation-permission-check
iam get-group group-name marker max-items page-size starting-token
iam get-group-policy group-name policy-name
iam get-human-readable-summary entity-arn locale
iam get-instance-profile instance-profile-name
iam get-mfa-device serial-number user-name
iam get-open-id-connect-provider open-id-connect-provider-arn
iam get-organizations-access-report job-id marker max-items sort-key
iam get-outbound-web-identity-federation-info
iam get-policy policy-arn
iam get-policy-version policy-arn version-id
iam get-role role-name
iam get-role-policy policy-name role-name
iam get-saml-provider saml-provider-arn
iam get-server-certificate server-certificate-name
iam get-service-last-accessed-details job-id marker max-items
iam get-service-last-accessed-details-with-entities job-id marker max-items service-namespace
iam get-service-linked-role-deletion-status deletion-task-id
iam get-ssh-public-key encoding ssh-public-key-id user-name
iam get-user user-name
iam get-user-policy policy-name user-name
iam list-access-keys marker max-items page-size starting-token user-name
iam list-account-aliases marker max-items page-size starting-token
iam list-attached-group-policies group-name marker max-items page-size path-prefix starting-token
iam list-attached-role-policies marker max-items page-size path-prefix role-name starting-token
iam list-attached-user-policies marker max-items page-size path-prefix starting-token user-name
iam list-delegation-requests marker max-items owner-id
iam list-entities-for-policy entity-filter marker max-items page-size path-prefix policy-arn policy-usage-filter starting-token
iam list-group-policies group-name marker max-items page-size starting-token
iam list-groups marker max-items page-size path-prefix starting-token
iam list-groups-for-user marker max-items page-size starting-token user-name
iam list-instance-profile-tags instance-profile-name marker max-items page-size starting-token
iam list-instance-profiles marker max-items page-size path-prefix starting-token
iam list-instance-profiles-for-role marker max-items page-size role-name starting-token
iam list-mfa-device-tags marker max-items page-size serial-number starting-token
iam list-mfa-devices marker max-items page-size starting-token user-name
iam list-open-id-connect-provider-tags marker max-items open-id-connect-provider-arn page-size starting-token
iam list-open-id-connect-providers
iam list-organizations-features
iam list-policies marker max-items no-only-attached only-attached page-size path-prefix policy-usage-filter scope starting-token
iam list-policies-granting-service-access arn marker service-namespaces
iam list-policy-tags marker max-items page-size policy-arn starting-token
iam list-policy-versions marker max-items page-size policy-arn starting-token
iam list-role-policies marker max-items page-size role-name starting-token
iam list-role-tags marker max-items page-size role-name starting-token
iam list-roles marker max-items page-size path-prefix starting-token
iam list-saml-provider-tags marker max-items page-size saml-provider-arn starting-token
iam list-saml-providers
iam list-server-certificate-tags marker max-items page-size server-certificate-name starting-token
iam list-server-certificates marker max-items page-size path-prefix starting-token
iam list-signing-certificates marker max-items page-size starting-token user-name
iam list-ssh-public-keys marker max-items page-size starting-token user-name
iam list-user-policies marker max-items page-size starting-token user-name
iam list-user-tags marker max-items page-size starting-token user-name
iam list-users marker max-items page-size path-prefix starting-token
kms describe-custom-key-stores custom-key-store-id custom-key-store-name limit marker max-items page-size starting-token
kms describe-key grant-tokens key-id
kms get-key-policy key-id policy-name
kms get-key-rotation-status key-id
kms get-public-key grant-tokens key-id
kms list-aliases key-id limit marker max-items page-size starting-token
kms list-grants grant-id grantee-principal key-id limit marker max-items page-size starting-token
kms list-key-policies key-id limit marker max-items page-size starting-token
kms list-key-rotations include-key-material key-id limit marker max-items page-size starting-token
kms list-keys limit marker max-items page-size starting-token
kms list-resource-tags key-id limit marker max-items page-size starting-token
kms list-retirable-grants limit marker max-items page-size retiring-principal starting-token
lambda list-aliases function-name function-version marker max-items page-size starting-token
lambda list-capacity-providers marker max-items page-size starting-token state
lambda list-code-signing-configs marker max-items page-size starting-token
lambda list-durable-executions-by-function durable-execution-name function-name marker max-items no-reverse-order page-size qualifier reverse-order started-after started-before starting-token statuses
lambda list-event-source-mappings event-source-arn function-name marker max-items page-size starting-token
lambda list-function-event-invoke-configs function-name marker max-items page-size starting-token
lambda list-function-versions-by-capacity-provider capacity-provider-name marker max-items page-size starting-token
lambda list-layer-versions compatible-architecture compatible-runtime layer-name marker max-items page-size starting-token
lambda list-layers compatible-architecture compatible-runtime marker max-items page-size starting-token
lambda list-provisioned-concurrency-configs function-name marker max-items page-size starting-token
lambda list-tags resource
logs describe-account-policies account-identifiers next-token policy-name policy-type
logs describe-configuration-templates delivery-destination-types limit log-types max-items next-token page-size resource-types service starting-token
logs describe-deliveries limit max-items next-token page-size starting-token
logs describe-delivery-destinations limit max-items next-token page-size starting-token
logs describe-delivery-sources limit max-items next-token page-size starting-token
logs describe-destinations destination-name-prefix limit max-items next-token page-size starting-token
logs describe-field-indexes log-group-identifiers next-token
logs describe-import-task-batches batch-import-status import-id limit next-token
logs describe-import-tasks import-id import-source-arn import-status limit next-token
logs describe-index-policies log-group-identifiers next-token
logs describe-log-groups account-identifiers include-linked-accounts limit log-group-class log-group-identifiers log-group-name-pattern log-group-name-prefix max-items next-token no-include-linked-accounts page-size starting-token
logs describe-log-streams descending limit log-group-identifier log-group-name log-stream-name-prefix max-items next-token no-descending order-by page-size starting-token
logs describe-lookup-tables lookup-table-name-prefix max-results next-token
logs describe-metric-filters filter-name-prefix limit log-group-name max-items metric-name metric-namespace next-token page-size starting-token
logs describe-queries log-group-name max-items max-results next-token page-size query-language starting-token status
logs describe-query-definitions max-results next-token query-definition-name-prefix query-language
logs describe-resource-policies limit max-items next-token page-size policy-scope resource-arn starting-token
logs get-data-protection-policy log-group-identifier
logs get-delivery id
logs get-delivery-destination name
logs get-delivery-destination-policy delivery-destination-name
logs get-delivery-source name
logs get-integration integration-name
logs get-log-anomaly-detector anomaly-detector-arn
logs get-log-events end-time limit log-group-identifier log-group-name log-stream-name next-token no-start-from-head no-unmask start-from-head start-time unmask
logs get-log-fields data-source-name data-source-type
logs get-log-group-fields log-group-identifier log-group-name time
logs get-log-record log-record-pointer no-unmask unmask
logs get-lookup-table lookup-table-arn
logs get-query-results query-id
logs get-scheduled-query identifier
logs get-scheduled-query-history end-time execution-statuses identifier max-items max-results next-token page-size start-time starting-token
logs get-transformer log-group-identifier
logs list-aggregate-log-group-summaries account-identifiers data-sources group-by include-linked-accounts limit log-group-class log-group-name-pattern max-items next-token no-include-linked-accounts page-size starting-token
logs list-anomalies anomaly-detector-arn limit max-items next-token page-size starting-token suppression-state
logs list-integrations integration-name-prefix integration-status integration-type
logs list-log-anomaly-detectors filter-log-group-arn limit max-items next-token page-size starting-token
logs list-log-groups account-identifiers data-sources field-index-names include-linked-accounts limit log-group-class log-group-name-pattern next-token no-include-linked-accounts
logs list-log-groups-for-query max-items max-results next-token page-size query-id starting-token
logs list-scheduled-queries max-items max-results next-token page-size starting-token state
logs list-sources-for-s3-table-integration integration-arn max-items max-results next-token page-size starting-token
logs list-tags-for-resource resource-arn
logs list-tags-log-group log-group-name
organizations describe-account account-id
organizations describe-create-account-status create-account-request-id
organizations describe-effective-policy policy-type target-id
organizations describe-handshake handshake-id
organizations describe-organization
organizations describe-organizational-unit organizational-unit-id
organizations describe-policy policy-id
organizations describe-resource-policy
organizations describe-responsibility-transfer id
organizations list-accounts max-items max-results next-token page-size starting-token
organizations list-accounts-for-parent max-items max-results next-token page-size parent-id starting-token
organizations list-accounts-with-invalid-effective-policy max-items max-results next-token page-size policy-type starting-token
organizations list-aws-service-access-for-organization max-items max-results next-token page-size starting-token
organizations list-children child-type max-items max-results next-token page-size parent-id starting-token
organizations list-create-account-status max-items max-results next-token page-size starting-token states
organizations list-delegated-administrators max-items max-results next-token page-size service-principal starting-token
organizations list-delegated-services-for-account account-id max-items max-results next-token page-size starting-token
organizations list-effective-policy-validation-errors account-id max-items max-results next-token page-size policy-type starting-token
organizations list-handshakes-for-account filter max-items max-results next-token page-size starting-token
organizations list-handshakes-for-organization filter max-items max-results next-token page-size starting-token
organizations list-inbound-responsibility-transfers id max-results next-token type
organizations list-organizational-units-for-parent max-items max-results next-token page-size parent-id starting-token
organizations list-outbound-responsibility-transfers max-results next-token type
organizations list-parents child-id max-items max-results next-token page-size starting-token
organizations list-policies filter max-items max-results next-token page-size starting-token
organizations list-policies-for-target filter max-items max-results next-token page-size starting-token target-id
organizations list-roots max-items max-results next-token page-size starting-token
organizations list-tags-for-resource max-items next-token resource-id starting-token
organizations list-targets-for-policy max-items max-results next-token page-size policy-id starting-token
pi describe-dimension-keys additional-metrics end-time filter group-by identifier max-results metric next-token partition-by period-in-seconds service-type start-time
pi get-dimension-key-details group group-identifier identifier requested-dimensions service-type
pi get-resource-metadata identifier service-type
pi get-resource-metrics end-time identifier max-results metric-queries next-token period-alignment period-in-seconds service-type start-time
pi list-available-resource-dimensions authorized-actions identifier max-results metrics next-token service-type
pi list-available-resource-metrics identifier max-results metric-types next-token service-type
pi list-performance-analysis-reports identifier list-tags max-results next-token no-list-tags service-type
pi list-tags-for-resource resource-arn service-type
rds describe-account-attributes
rds describe-blue-green-deployments blue-green-deployment-identifier filters marker max-items max-records page-size starting-token
rds describe-certificates certificate-identifier filters marker max-items max-records page-size starting-token
rds describe-db-cluster-automated-backups db-cluster-identifier db-cluster-resource-id filters marker max-items max-records page-size starting-token
rds describe-db-cluster-backtracks backtrack-identifier db-cluster-identifier filters marker max-items max-records page-size starting-token
rds describe-db-cluster-endpoints db-cluster-endpoint-identifier db-cluster-identifier filters marker max-items max-records page-size starting-token
rds describe-db-cluster-parameter-groups db-cluster-parameter-group-name filters marker max-items max-records page-size starting-token
rds describe-db-cluster-parameters db-cluster-parameter-group-name filters marker max-items max-records page-size source starting-token
rds describe-db-cluster-snapshot-attributes db-cluster-snapshot-identifier
rds describe-db-cluster-snapshots db-cluster-identifier db-cluster-resource-id db-cluster-snapshot-identifier filters include-public include-shared marker max-items max-records no-include-public no-include-shared page-size snapshot-type starting-token
rds describe-db-clusters db-cluster-identifier filters include-shared marker max-items max-records no-include-shared page-size starting-token
rds describe-db-engine-versions db-parameter-group-family default-only engine engine-version filters include-all list-supported-character-sets list-supported-timezones marker max-items max-records no-default-only no-include-all no-list-supported-character-sets no-list-supported-timezones page-size starting-token
rds describe-db-instance-automated-backups db-instance-automated-backups-arn db-instance-identifier dbi-resource-id filters marker max-items max-records page-size starting-token
rds describe-db-instances db-instance-identifier filters marker max-items max-records page-size starting-token
rds describe-db-log-files db-instance-identifier file-last-written file-size filename-contains filters marker max-items max-records page-size starting-token
rds describe-db-major-engine-versions engine major-engine-version marker max-items max-records page-size starting-token
rds describe-db-parameter-groups db-parameter-group-name filters marker max-items max-records page-size starting-token
rds describe-db-parameters db-parameter-group-name filters marker max-items max-records page-size source starting-token
rds describe-db-proxies db-proxy-name filters marker max-items max-records page-size starting-token
rds describe-db-proxy-endpoints db-proxy-endpoint-name db-proxy-name filters marker max-items max-records page-size starting-token
rds describe-db-proxy-targets db-proxy-name filters marker max-items max-records page-size starting-token target-group-name
rds describe-db-security-groups db-security-group-name filters marker max-items max-records page-size starting-token
rds describe-db-shard-groups db-shard-group-identifier filters marker max-records
rds describe-db-snapshot-attributes db-snapshot-identifier
rds describe-db-snapshot-tenant-databases db-instance-identifier db-snapshot-identifier dbi-resource-id filters marker max-items max-records page-size snapshot-type starting-token
rds describe-db-snapshots db-instance-identifier db-snapshot-identifier dbi-resource-id filters include-public include-shared marker max-items max-records no-include-public no-include-shared page-size snapshot-type starting-token
rds describe-db-subnet-groups db-subnet-group-name filters marker max-items max-records page-size starting-token
rds describe-engine-default-cluster-parameters db-parameter-group-family filters marker max-items max-records page-size starting-token
rds describe-engine-default-parameters db-parameter-group-family filters marker max-items max-records page-size starting-token
rds describe-event-categories filters source-type
rds describe-event-subscriptions filters marker max-items max-records page-size starting-token subscription-name
rds describe-events duration end-time event-categories filters marker max-items max-records page-size source-identifier source-type start-time starting-token
rds describe-global-clusters filters global-cluster-identifier marker max-items max-records page-size starting-token
rds describe-integrations filters integration-identifier marker max-items max-records page-size starting-token
rds describe-option-group-options engine-name filters major-engine-version marker max-items max-records page-size starting-token
rds describe-orderable-db-instance-options availability-zone-group db-instance-class engine engine-version filters license-model marker max-items max-records no-vpc page-size starting-token vpc
rds describe-pending-maintenance-actions filters marker max-items max-records page-size resource-identifier starting-token
rds describe-reserved-db-instances db-instance-class duration filters lease-id marker max-items max-records multi-az no-multi-az offering-type page-size product-description reserved-db-instance-id reserved-db-instances-offering-id starting-token
rds describe-reserved-db-instances-offerings db-instance-class duration filters marker max-items max-records multi-az no-multi-az offering-type page-size product-description reserved-db-instances-offering-id starting-token
rds describe-source-regions filters marker max-items max-records page-size region-name starting-token
rds describe-valid-db-instance-modifications db-instance-identifier
rds list-tags-for-resource filters resource-name
route53 get-account-limit type
route53 get-change id
route53 get-checker-ip-ranges
route53 get-dnssec hosted-zone-id
route53 get-geo-location continent-code country-code subdivision-code
route53 get-health-check health-check-id
route53 get-health-check-count
route53 get-health-check-last-failure-reason health-check-id
route53 get-health-check-status health-check-id
route53 get-hosted-zone id
route53 get-hosted-zone-count
route53 get-hosted-zone-limit hosted-zone-id type
route53 get-query-logging-config id
route53 get-reusable-delegation-set id
route53 get-reusable-delegation-set-limit delegation-set-id type
route53 get-traffic-policy id traffic-policy-version
route53 get-traffic-policy-instance id
route53 get-traffic-policy-instance-count
route53 list-cidr-blocks collection-id location-name max-items max-results next-token page-size starting-token
route53 list-cidr-collections max-items max-results next-token page-size starting-token
route53 list-cidr-locations collection-id max-items max-results next-token page-size starting-token
route53 list-geo-locations max-items start-continent-code start-country-code start-subdivision-code
route53 list-health-checks marker max-items page-size starting-token
route53 list-hosted-zones delegation-set-id hosted-zone-type marker max-items page-size starting-token
route53 list-hosted-zones-by-name dns-name hosted-zone-id max-items
route53 list-hosted-zones-by-vpc max-items next-token vpc-id vpc-region
route53 list-query-logging-configs hosted-zone-id max-items max-results next-token page-size starting-token
route53 list-resource-record-sets hosted-zone-id max-items page-size start-record-identifier start-record-name start-record-type starting-token
route53 list-reusable-delegation-sets marker max-items
route53 list-tags-for-resource resource-id resource-type
route53 list-tags-for-resources resource-ids resource-type
route53 list-traffic-policies max-items traffic-policy-id-marker
route53 list-traffic-policy-instances hosted-zone-id-marker max-items traffic-policy-instance-name-marker traffic-policy-instance-type-marker
route53 list-traffic-policy-instances-by-hosted-zone hosted-zone-id max-items traffic-policy-instance-name-marker traffic-policy-instance-type-marker
route53 list-traffic-policy-instances-by-policy hosted-zone-id-marker max-items traffic-policy-id traffic-policy-instance-name-marker traffic-policy-instance-type-marker traffic-policy-version
route53 list-traffic-policy-versions id max-items traffic-policy-version-marker
s3api get-bucket-abac bucket expected-bucket-owner
s3api get-bucket-accelerate-configuration bucket expected-bucket-owner request-payer
s3api get-bucket-acl bucket expected-bucket-owner
s3api get-bucket-analytics-configuration bucket expected-bucket-owner id
s3api get-bucket-cors bucket expected-bucket-owner
s3api get-bucket-encryption bucket expected-bucket-owner
s3api get-bucket-intelligent-tiering-configuration bucket expected-bucket-owner id
s3api get-bucket-inventory-configuration bucket expected-bucket-owner id
s3api get-bucket-lifecycle bucket expected-bucket-owner
s3api get-bucket-lifecycle-configuration bucket expected-bucket-owner
s3api get-bucket-location bucket expected-bucket-owner
s3api get-bucket-logging bucket expected-bucket-owner
s3api get-bucket-metadata-configuration bucket expected-bucket-owner
s3api get-bucket-metadata-table-configuration bucket expected-bucket-owner
s3api get-bucket-metrics-configuration bucket expected-bucket-owner id
s3api get-bucket-notification bucket expected-bucket-owner
s3api get-bucket-notification-configuration bucket expected-bucket-owner
s3api get-bucket-ownership-controls bucket expected-bucket-owner
s3api get-bucket-policy bucket expected-bucket-owner
s3api get-bucket-policy-status bucket expected-bucket-owner
s3api get-bucket-replication bucket expected-bucket-owner
s3api get-bucket-request-payment bucket expected-bucket-owner
s3api get-bucket-tagging bucket expected-bucket-owner
s3api get-bucket-versioning bucket expected-bucket-owner
s3api get-bucket-website bucket expected-bucket-owner
s3api get-public-access-block bucket expected-bucket-owner
s3api list-bucket-analytics-configurations bucket continuation-token expected-bucket-owner
s3api list-bucket-intelligent-tiering-configurations bucket continuation-token expected-bucket-owner
s3api list-bucket-inventory-configurations bucket continuation-token expected-bucket-owner
s3api list-bucket-metrics-configurations bucket continuation-token expected-bucket-owner
s3api list-buckets bucket-region continuation-token max-buckets max-items page-size prefix starting-token
s3api list-directory-buckets continuation-token max-directory-buckets max-items page-size starting-token
s3api list-multipart-uploads bucket delimiter encoding-type expected-bucket-owner key-marker max-items max-uploads page-size prefix request-payer starting-token upload-id-marker
s3api list-object-versions bucket delimiter encoding-type expected-bucket-owner key-marker max-items max-keys optional-object-attributes page-size prefix request-payer starting-token version-id-marker
s3api list-objects bucket delimiter encoding-type expected-bucket-owner marker max-items max-keys optional-object-attributes page-size prefix request-payer starting-token
s3api list-objects-v2 bucket continuation-token delimiter encoding-type expected-bucket-owner fetch-owner max-items max-keys no-fetch-owner optional-object-attributes page-size prefix request-payer start-after starting-token
s3api list-parts bucket expected-bucket-owner key max-items max-parts page-size part-number-marker request-payer sse-customer-algorithm sse-customer-key sse-customer-key-md5 starting-token upload-id
secretsmanager describe-secret secret-id
secretsmanager list-secret-version-ids include-deprecated max-results next-token no-include-deprecated secret-id
secretsmanager list-secrets filters include-planned-deletion max-items max-results next-token no-include-planned-deletion page-size sort-by sort-order starting-token
sns get-data-protection-policy resource-arn
sns get-endpoint-attributes endpoint-arn
sns get-platform-application-attributes platform-application-arn
sns get-sms-attributes attributes
sns get-sms-sandbox-account-status
sns get-subscription-attributes subscription-arn
sns get-topic-attributes topic-arn
sns list-endpoints-by-platform-application max-items next-token platform-application-arn starting-token
sns list-platform-applications max-items next-token starting-token
sns list-subscriptions max-items next-token starting-token
sns list-subscriptions-by-topic max-items next-token starting-token topic-arn
sns list-tags-for-resource resource-arn
sns list-topics max-items next-token starting-token
sqs get-queue-attributes attribute-names queue-url
sqs list-dead-letter-source-queues max-items max-results next-token page-size queue-url starting-token
sqs list-message-move-tasks max-results source-arn
sqs list-queue-tags queue-url
sqs list-queues max-items max-results next-token page-size queue-name-prefix starting-token
ssm describe-activations filters max-items max-results next-token page-size starting-token
ssm describe-automation-executions filters max-items max-results next-token page-size starting-token
ssm describe-automation-step-executions automation-execution-id filters max-items max-results next-token no-reverse-order page-size reverse-order starting-token
ssm describe-available-patches filters max-items max-results next-token page-size starting-token
ssm describe-document document-version name version-name
ssm describe-document-permission max-results name next-token permission-type
ssm describe-effective-instance-associations instance-id max-items max-results next-token page-size starting-token
ssm describe-effective-patches-for-patch-baseline baseline-id max-items max-results next-token page-size starting-token
ssm describe-instance-associations-status instance-id max-items max-results next-token page-size starting-token
ssm describe-instance-information filters instance-information-filter-list max-items max-results next-token page-size starting-token
ssm describe-instance-patch-states instance-ids max-items max-results next-token page-size starting-token
ssm describe-instance-patch-states-for-patch-group filters max-items max-results next-token page-size patch-group starting-token
ssm describe-instance-patches filters instance-id max-items max-results next-token page-size starting-token
ssm describe-instance-properties filters-with-operator instance-property-filter-list max-items max-results next-token page-size starting-token
ssm describe-inventory-deletions deletion-id max-items max-results next-token page-size starting-token
ssm describe-maintenance-window-execution-tasks filters max-items max-results next-token page-size starting-token window-execution-id
ssm describe-maintenance-window-executions filters max-items max-results next-token page-size starting-token window-id
ssm describe-maintenance-window-schedule filters max-items max-results next-token page-size resource-type starting-token targets window-id
ssm describe-maintenance-window-targets filters max-items max-results next-token page-size starting-token window-id
ssm describe-maintenance-windows filters max-items max-results next-token page-size starting-token
ssm describe-maintenance-windows-for-target max-items max-results next-token page-size resource-type starting-token targets
ssm describe-ops-items max-items max-results next-token ops-item-filters page-size starting-token
ssm describe-parameters filters max-items max-results next-token no-shared page-size parameter-filters shared starting-token
ssm describe-patch-baselines filters max-items max-results next-token page-size starting-token
ssm describe-patch-group-state patch-group
ssm describe-patch-groups filters max-items max-results next-token page-size starting-token
ssm describe-patch-properties max-items max-results next-token operating-system page-size patch-set property starting-token
ssm list-associations association-filter-list max-items max-results next-token page-size starting-token
ssm list-compliance-items filters max-items max-results next-token page-size resource-ids resource-types starting-token
ssm list-compliance-summaries filters max-items max-results next-token page-size starting-token
ssm list-document-metadata-history document-version max-results metadata name next-token
ssm list-document-versions max-items max-results name next-token page-size starting-token
ssm list-documents document-filter-list filters max-items max-results next-token page-size starting-token
ssm list-inventory-entries filters instance-id max-results next-token type-name
ssm list-nodes filters max-items max-results next-token page-size starting-token sync-name
ssm list-nodes-summary aggregators filters max-items max-results next-token page-size starting-token sync-name
ssm list-ops-item-events filters max-items max-results next-token page-size starting-token
ssm list-ops-item-related-items filters max-items max-results next-token ops-item-id page-size starting-token
ssm list-ops-metadata filters max-items max-results next-token page-size starting-token
ssm list-resource-compliance-summaries filters max-items max-results next-token page-size starting-token
ssm list-resource-data-sync max-items max-results next-token page-size starting-token sync-type
ssm list-tags-for-resource resource-id resource-type
sts get-caller-identity
wafv2 describe-all-managed-products scope
wafv2 describe-managed-products-by-vendor scope vendor-name
wafv2 describe-managed-rule-group name scope vendor-name version-name
wafv2 get-decrypted-api-key api-key scope
wafv2 get-ip-set id name scope
wafv2 get-logging-configuration log-scope log-type resource-arn
wafv2 get-managed-rule-set id name scope
wafv2 get-mobile-sdk-release platform release-version
wafv2 get-permission-policy resource-arn
wafv2 get-rate-based-statement-managed-keys rule-group-rule-name rule-name scope web-acl-id web-acl-name
wafv2 get-regex-pattern-set id name scope
wafv2 get-rule-group arn id name scope
wafv2 get-sampled-requests max-items rule-metric-name scope time-window web-acl-arn
wafv2 get-top-path-statistics-by-traffic bot-category bot-name bot-organization limit next-marker number-of-top-traffic-bots-per-path scope time-window uri-path-prefix web-acl-arn
wafv2 get-web-acl arn id name scope
wafv2 get-web-acl-for-resource resource-arn
wafv2 list-available-managed-rule-group-versions limit name next-marker scope vendor-name
wafv2 list-available-managed-rule-groups limit next-marker scope
wafv2 list-ip-sets limit next-marker scope
wafv2 list-logging-configurations limit log-scope next-marker scope
wafv2 list-managed-rule-sets limit next-marker scope
wafv2 list-mobile-sdk-releases limit next-marker platform
wafv2 list-regex-pattern-sets limit next-marker scope
wafv2 list-resources-for-web-acl resource-type web-acl-arn
wafv2 list-rule-groups limit next-marker scope
wafv2 list-tags-for-resource limit next-marker resource-arn
wafv2 list-web-acls limit next-marker scope
`
