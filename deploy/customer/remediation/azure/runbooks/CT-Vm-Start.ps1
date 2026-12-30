<#
.SYNOPSIS
  Starts one virtual machine again (rollback of CT-Vm-Deallocate).

.DESCRIPTION
  You own this runbook. Cost Telemetry starts it with exactly two parameters
  and cannot change it. It acts only on a machine tagged ct:remediation=allowed
  and never on a machine that has the tag ct:protect. It stops when the
  Automation variable CT-AutomationState is not "allowed".
#>
param(
    [Parameter(Mandatory = $true)][string]$ResourceId,
    [Parameter(Mandatory = $true)][string]$ExecutionId
)

$ErrorActionPreference = 'Stop'

if ($ExecutionId -notmatch '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$') { throw 'ExecutionId must be a UUID.' }
if ($ResourceId -notmatch '^/subscriptions/(?<sub>[0-9a-fA-F-]{36})/resourceGroups/(?<rg>[^/]{1,90})/providers/Microsoft\.Compute/virtualMachines/(?<vm>[^/]{1,64})$') {
    throw 'ResourceId must be the ID of a virtual machine.'
}
$subscription, $group, $name = $Matches['sub'], $Matches['rg'], $Matches['vm']

if ((Get-AutomationVariable -Name 'CT-AutomationState') -ne 'allowed') { throw 'Automation is blocked (CT-AutomationState).' }

Disable-AzContextAutosave -Scope Process | Out-Null
Connect-AzAccount -Identity -Subscription $subscription | Out-Null

$vm = Get-AzVM -ResourceGroupName $group -Name $name
$tags = @{}
if ($vm.Tags) { foreach ($k in $vm.Tags.Keys) { $tags[$k.ToLowerInvariant()] = $vm.Tags[$k] } }
if ($tags.ContainsKey('ct:protect')) { throw "Machine $name has the tag ct:protect." }
if ($tags['ct:remediation'] -ne 'allowed') { throw "Machine $name is not tagged ct:remediation=allowed." }

Start-AzVM -ResourceGroupName $group -Name $name | Out-Null

$state = (Get-AzVM -ResourceGroupName $group -Name $name -Status).Statuses | Where-Object { $_.Code -like 'PowerState/*' } | Select-Object -First 1
if ($state.Code -ne 'PowerState/running') { throw "Machine $name is $($state.Code), not running." }
Write-Output "execution=$ExecutionId machine=$name state=$($state.Code)"
