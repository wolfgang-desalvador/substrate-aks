param clusterName string
param identityName string
param location string
param tags object

// Keep the node and endpoint subnets outside both the service and overlay pod CIDRs.
resource network 'Microsoft.Network/virtualNetworks@2024-05-01' = {
  name: '${clusterName}-network'
  location: location
  tags: tags
  properties: {
    addressSpace: {
      addressPrefixes: ['10.224.0.0/16']
    }
    subnets: [
      {
        name: 'nodes'
        properties: {
          addressPrefix: '10.224.0.0/22'
        }
      }
      {
        name: 'endpoints'
        properties: {
          addressPrefix: '10.224.4.0/27'
          privateEndpointNetworkPolicies: 'Disabled'
        }
      }
    ]
  }
}

// AKS needs subnet access before it can create either node pool.
resource control 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: identityName
  location: location
  tags: tags
}

resource networkGrant 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(network.id, control.id, 'Network Contributor')
  scope: network
  properties: {
    principalId: control.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '4d97b98b-1d4f-4787-a291-c67834d212e7')
  }
}

resource zone 'Microsoft.Network/privateDnsZones@2024-06-01' = {
  name: 'privatelink.file.${environment().suffixes.storage}'
  location: 'global'
  tags: tags
}

resource link 'Microsoft.Network/privateDnsZones/virtualNetworkLinks@2024-06-01' = {
  parent: zone
  name: clusterName
  location: 'global'
  tags: tags
  properties: {
    registrationEnabled: false
    virtualNetwork: {
      id: network.id
    }
  }
}

output nodeSubnetId string = '${network.id}/subnets/nodes'
output endpointSubnetId string = '${network.id}/subnets/endpoints'
output zoneId string = zone.id
