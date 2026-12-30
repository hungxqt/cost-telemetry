// Cost Telemetry managed remediation in one Azure subscription (Optimization
// Playbooks, ADR-0017). Opt-in. You own everything here:
//
//   - an Automation account that holds only the two Cost Telemetry runbooks
//     (CT-Vm-Deallocate and its rollback CT-Vm-Start);
//   - a trigger identity that the cell signs in as, with the Automation Job
//     Operator role on that account and nothing else: it can start, read and
//     stop jobs, it cannot change a resource;
//   - the account's own managed identity, which the runbooks use. Give it the
//     right to start and deallocate virtual machines with vm-power-role.bicep.
//
//   az deployment group create -g <rg> -f remediation.bicep \
//     -p issuer=<issuer> subject=<remediation role ARN> audience=<audience>
//
// issuer and audience are those of the data source. subject is the cell's
// remediation role for your tenant, not the role that reads. The identity
// that reads cost data cannot start a runbook, and the cell refuses a
// connection whose client ID is the reader's.
//
// A template cannot carry runbook content. After the deployment, upload and
// publish the two scripts in runbooks/ (see README.md).

targetScope = 'resourceGroup'

@description('Issuer URL of the Cost Telemetry cell (the same as for the data source).')
param issuer string

@description('ARN of the cell\'s remediation role for your tenant (Terraform output remediation_role_arns).')
param subject string

@description('Audience of the data source, ct-src-<32 hex>.')
@maxLength(39)
param audience string

@description('Name of the Automation account. Keep it dedicated: the trigger identity may start every runbook in it.')
param automationAccountName string = 'ct-remediation'

@description('Name of the user-assigned managed identity the cell signs in as.')
param triggerIdentityName string = 'ct-remediation-trigger'

@description('Your kill switch: blocked makes every runbook stop before it changes anything.')
@allowed([
  'allowed'
  'blocked'
])
param automationState string = 'allowed'

param location string = resourceGroup().location

// Built-in role: Automation Job Operator (create and manage jobs of runbooks).
var automationJobOperator = subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '4fe576fe-1146-4730-92eb-48519fa6bf9f')

resource trigger 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: triggerIdentityName
  location: location
}

// Entra accepts the cell's token only with this issuer, subject and audience.
// The subject is the remediation role: a token of the role that reads is not
// accepted for this identity.
resource credential 'Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials@2023-01-31' = {
  parent: trigger
  name: 'cost-telemetry-remediation-${uniqueString(audience, subject)}'
  properties: {
    issuer: issuer
    subject: subject
    audiences: [
      audience
    ]
  }
}

resource account 'Microsoft.Automation/automationAccounts@2023-11-01' = {
  name: automationAccountName
  location: location
  identity: {
    type: 'SystemAssigned'
  }
  properties: {
    sku: {
      name: 'Basic'
    }
    disableLocalAuth: true
    publicNetworkAccess: true
  }
}

// Read by every runbook before it changes anything.
resource state 'Microsoft.Automation/automationAccounts/variables@2023-11-01' = {
  parent: account
  name: 'CT-AutomationState'
  properties: {
    description: 'Cost Telemetry managed remediation: allowed or blocked'
    isEncrypted: false
    value: '"${automationState}"'
  }
}

resource deallocate 'Microsoft.Automation/automationAccounts/runbooks@2023-11-01' = {
  parent: account
  name: 'CT-Vm-Deallocate'
  location: location
  properties: {
    runbookType: 'PowerShell'
    description: 'Deallocate one virtual machine tagged ct:remediation=allowed. Parameters: ResourceId, ExecutionId.'
    logProgress: false
    logVerbose: false
  }
}

resource start 'Microsoft.Automation/automationAccounts/runbooks@2023-11-01' = {
  parent: account
  name: 'CT-Vm-Start'
  location: location
  properties: {
    runbookType: 'PowerShell'
    description: 'Start one virtual machine tagged ct:remediation=allowed (rollback of CT-Vm-Deallocate). Parameters: ResourceId, ExecutionId.'
    logProgress: false
    logVerbose: false
  }
}

// The trigger identity manages jobs of this account only.
resource operator 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  scope: account
  name: guid(account.id, trigger.id, automationJobOperator)
  properties: {
    roleDefinitionId: automationJobOperator
    principalId: trigger.properties.principalId
    principalType: 'ServicePrincipal'
  }
}

@description('client_id of the remediation connection.')
output clientId string = trigger.properties.clientId

@description('automation_account of the remediation connection.')
output automationAccount string = account.name

@description('resource_group of the remediation connection.')
output resourceGroupName string = resourceGroup().name

@description('Principal ID of the account\'s identity, for vm-power-role.bicep.')
output runbookPrincipalId string = account.identity.principalId
