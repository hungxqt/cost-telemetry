// The right of the Cost Telemetry runbooks to deallocate and start virtual
// machines in one subscription (ADR-0017). Deploy once per subscription whose
// machines the runbooks may touch:
//
//   az deployment sub create -l <region> -f vm-power-role.bicep \
//     -p principalId=<runbookPrincipalId output of remediation.bicep>
//
// The role cannot delete, resize, create or reconfigure anything. The
// runbooks themselves act only on machines tagged ct:remediation=allowed and
// never on a machine that has the tag ct:protect.

targetScope = 'subscription'

@description('runbookPrincipalId output of remediation.bicep: the Automation account\'s managed identity.')
param principalId string

@description('Name of the custom role.')
param roleName string = 'Cost Telemetry VM power operator'

resource role 'Microsoft.Authorization/roleDefinitions@2022-04-01' = {
  name: guid(subscription().id, roleName)
  properties: {
    roleName: roleName
    description: 'Read, deallocate and start virtual machines. Used by the Cost Telemetry runbooks.'
    type: 'CustomRole'
    assignableScopes: [
      subscription().id
    ]
    permissions: [
      {
        actions: [
          'Microsoft.Compute/virtualMachines/read'
          'Microsoft.Compute/virtualMachines/instanceView/read'
          'Microsoft.Compute/virtualMachines/deallocate/action'
          'Microsoft.Compute/virtualMachines/start/action'
        ]
        notActions: []
        dataActions: []
        notDataActions: []
      }
    ]
  }
}

resource assignment 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(subscription().id, principalId, role.id)
  properties: {
    roleDefinitionId: role.id
    principalId: principalId
    principalType: 'ServicePrincipal'
  }
}
