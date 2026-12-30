// Read-only access of one Cost Telemetry source to an Azure Cost Management
// FOCUS export (ADR-0014). Deploy it in the resource group of the storage
// account that receives the export, twice:
//
//   1. without issuer, subject and audience: creates the identity and its
//      read role; send the clientId output to the operator, who adds the
//      source and gets the source's issuer, subject and audience;
//   2. with them: adds the federated credential.
//
//   az deployment group create -g <rg> -f cost-read.bicep \
//     -p storageAccountName=<account> containerName=<container> \
//        issuer=<issuer> subject=<subject> audience=<audience>
//
// issuer, subject and audience are printed by "ingest source add" (and shown
// in the source's trust details in the UI). No secret is created: the cell
// signs in with a short-lived token that only this federated credential
// accepts. Subscription-level roles for Advisor, metrics and the Query API
// reconciliation are in subscription-roles.bicep.

targetScope = 'resourceGroup'

@description('Storage account that receives the FOCUS export.')
param storageAccountName string

@description('Container of the export.')
param containerName string

@description('Issuer URL of the Cost Telemetry cell (outbound identity federation of its AWS account); empty in the first deployment.')
param issuer string = ''

@description('Token subject: the ARN of the IAM role that signs the tokens of your tenant; empty in the first deployment.')
param subject string = ''

@description('Audience of this source, ct-src-<32 hex>; every source has its own. Empty in the first deployment.')
@maxLength(39)
param audience string = ''

@description('Only for managed remediation (ADR-0017): the ARN of the cell\'s remediation role for your tenant. It may then sign in as this read-only identity to read the state of a resource right before and after it starts your runbook. Empty otherwise.')
param remediationSubject string = ''

@description('Name of the user-assigned managed identity.')
param identityName string = 'ct-cost-read'

param location string = resourceGroup().location

// Built-in role: Storage Blob Data Reader (read blobs, list containers).
var storageBlobDataReader = subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '2a2b9908-6ea1-4ae2-8e65-a410df84e7d1')

resource identity 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: identityName
  location: location
}

// Entra accepts the cell's token only with this exact issuer, subject and
// audience. Changes take a few minutes to propagate (AADSTS70021 until then).
resource credential 'Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials@2023-01-31' = if (!empty(audience)) {
  parent: identity
  name: 'cost-telemetry-${uniqueString(audience)}'
  properties: {
    issuer: issuer
    subject: subject
    audiences: [
      audience
    ]
  }
}

// Managed remediation: the remediation role reads with the same read-only
// identity. The identity that starts runbooks is in remediation/azure.
resource remediationCredential 'Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials@2023-01-31' = if (!empty(audience) && !empty(remediationSubject)) {
  parent: identity
  name: 'cost-telemetry-remediation-${uniqueString(audience)}'
  dependsOn: [
    credential
  ]
  properties: {
    issuer: issuer
    subject: remediationSubject
    audiences: [
      audience
    ]
  }
}

resource account 'Microsoft.Storage/storageAccounts@2023-05-01' existing = {
  name: storageAccountName
}

resource blobService 'Microsoft.Storage/storageAccounts/blobServices@2023-05-01' existing = {
  parent: account
  name: 'default'
}

resource container 'Microsoft.Storage/storageAccounts/blobServices/containers@2023-05-01' existing = {
  parent: blobService
  name: containerName
}

// Read access to the export container only, not to the whole account.
resource readExport 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  scope: container
  name: guid(container.id, identity.id, storageBlobDataReader)
  properties: {
    roleDefinitionId: storageBlobDataReader
    principalId: identity.properties.principalId
    principalType: 'ServicePrincipal'
  }
}

@description('Entra tenant ID to enter in the source (entra_tenant_id).')
output entraTenantId string = identity.properties.tenantId

@description('Client ID of the managed identity to enter in the source (client_id).')
output clientId string = identity.properties.clientId

@description('Principal ID, for subscription-roles.bicep.')
output principalId string = identity.properties.principalId

@description('Region of the storage account (storage_region of the source).')
output storageRegion string = account.location
