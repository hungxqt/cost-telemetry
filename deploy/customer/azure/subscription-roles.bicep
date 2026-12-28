// Optional subscription roles of the Cost Telemetry managed identity
// (cost-read.bicep): deploy once per subscription whose recommendations,
// metrics or costs the cell should read.
//
//   az deployment sub create -l <region> -f subscription-roles.bicep \
//     -p principalId=<principalId output of cost-read.bicep>
//
// Every role is read-only. Billing account, billing profile and enrollment
// scopes do not use Azure RBAC: for Query API reconciliation at those scopes,
// assign a billing reader role to the identity in Cost Management + Billing.

targetScope = 'subscription'

@description('principalId output of cost-read.bicep.')
param principalId string

@description('Reader: Azure Advisor cost recommendations of the subscription.')
param advisor bool = true

@description('Monitoring Reader: CPU metrics that verify rightsizing recommendations.')
param metrics bool = true

@description('Cost Management Reader: Query API reconciliation of a subscription-scope export.')
param costQuery bool = false

var roles = {
  reader: 'acdd72a7-3385-48ef-bd42-f606fba81ae7'
  monitoringReader: '43d0d8ad-25c7-4714-9337-8ba259a9fe05'
  costManagementReader: '72fafb9e-0641-4937-9268-a91bfd8191a3'
}

var wanted = concat(advisor ? [roles.reader] : [], metrics ? [roles.monitoringReader] : [], costQuery ? [roles.costManagementReader] : [])

resource assignments 'Microsoft.Authorization/roleAssignments@2022-04-01' = [for role in wanted: {
  name: guid(subscription().id, principalId, role)
  properties: {
    roleDefinitionId: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', role)
    principalId: principalId
    principalType: 'ServicePrincipal'
  }
}]
