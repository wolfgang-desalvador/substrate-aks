param clusterName string
param location string
param issuer string
param tags object
param useDataPlaneApi bool
param endpointSubnetId string
param zoneId string

resource files 'Microsoft.Storage/storageAccounts@2025-06-01' = {
  name: 'atefiles${uniqueString(resourceGroup().id, clusterName)}'
  location: location
  tags: tags
  kind: 'FileStorage'
  sku: {
    name: 'PremiumV2_LRS'
  }
  properties: {
    allowBlobPublicAccess: false
    minimumTlsVersion: 'TLS1_2'
    publicNetworkAccess: 'Disabled'
    // Kernel NFS mounts are restricted to the private endpoint, without AZNFS TLS.
    supportsHttpsTrafficOnly: false
    allowSharedKeyAccess: false
  }
}

resource service 'Microsoft.Storage/storageAccounts/fileServices@2025-06-01' = {
  parent: files
  name: 'default'
  properties: {
    shareDeleteRetentionPolicy: {
      enabled: false
    }
  }
}

resource endpoint 'Microsoft.Network/privateEndpoints@2024-05-01' = {
  name: '${clusterName}-files'
  location: location
  tags: tags
  properties: {
    subnet: {
      id: endpointSubnetId
    }
    privateLinkServiceConnections: [
      {
        name: 'file'
        properties: {
          privateLinkServiceId: files.id
          groupIds: ['file']
        }
      }
    ]
  }
}

resource dns 'Microsoft.Network/privateEndpoints/privateDnsZoneGroups@2024-05-01' = {
  parent: endpoint
  name: 'default'
  properties: {
    privateDnsZoneConfigs: [
      {
        name: 'file'
        properties: {
          privateDnsZoneId: zoneId
        }
      }
    ]
  }
}

resource controller 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${clusterName}-csi-azurefile-controller'
  location: location
  tags: tags
}

resource federation 'Microsoft.ManagedIdentity/userAssignedIdentities/federatedIdentityCredentials@2023-01-31' = {
  parent: controller
  name: 'substrate-azurefile'
  properties: {
    issuer: issuer
    audiences: ['api://AzureADTokenExchange']
    subject: 'system:serviceaccount:kube-system:csi-azurefile-controller-sa'
  }
}

var storageAccountContributor = subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '17d1049b-9a84-46fb-8f53-869881c3d3ab')
resource grant 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(files.id, controller.id, storageAccountContributor)
  scope: files
  properties: {
    principalId: controller.properties.principalId
    principalType: 'ServicePrincipal'
    roleDefinitionId: storageAccountContributor
  }
}

output infrastructure object = {
  storageAccount: files.name
  controllerClientId: controller.properties.clientId
  protocol: 'nfs'
  useDataPlaneApi: useDataPlaneApi
}
