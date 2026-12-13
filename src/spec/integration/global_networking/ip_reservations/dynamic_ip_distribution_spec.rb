require 'spec_helper'

describe 'dynamic_ip_distribution', type: :integration do
  with_reset_sandbox_before_each

  def cloud_config(distribution: nil)
    cloud_config_hash = SharedSupport::DeploymentManifestHelper.simple_cloud_config
    network = cloud_config_hash['networks'].first
    network['subnets'] = [
      SharedSupport::DeploymentManifestHelper.make_subnet(available_ips: 6, range: '192.168.1.0/24'),
      SharedSupport::DeploymentManifestHelper.make_subnet(available_ips: 6, range: '192.168.2.0/24'),
    ]
    network['dynamic_ip_distribution'] = distribution if distribution
    cloud_config_hash
  end

  def instance_ips_by_subnet
    director.instances(deployment_name: 'my-deploy').map(&:ips).flatten
            .group_by { |ip| ip.split('.')[0..2].join('.') }
            .transform_values(&:size)
  end

  before do
    create_and_upload_test_release
    upload_stemcell
  end

  it 'fills the first subnet before the next one by default' do
    upload_cloud_config(cloud_config_hash: cloud_config)
    deploy_simple_manifest(
      manifest_hash: SharedSupport::DeploymentManifestHelper.deployment_manifest(name: 'my-deploy', instances: 4),
    )

    expect(instance_ips_by_subnet).to eq('192.168.1' => 4)
  end

  it 'spreads instances evenly across subnets with least_loaded' do
    upload_cloud_config(cloud_config_hash: cloud_config(distribution: 'least_loaded'))
    deploy_simple_manifest(
      manifest_hash: SharedSupport::DeploymentManifestHelper.deployment_manifest(name: 'my-deploy', instances: 4),
    )

    expect(instance_ips_by_subnet).to eq('192.168.1' => 2, '192.168.2' => 2)
  end

  it 'keeps existing IPs when switching to least_loaded and balances only new instances' do
    manifest_hash = SharedSupport::DeploymentManifestHelper.deployment_manifest(name: 'my-deploy', instances: 2)

    upload_cloud_config(cloud_config_hash: cloud_config)
    deploy_simple_manifest(manifest_hash: manifest_hash)
    original_instances = director.instances(deployment_name: 'my-deploy')

    upload_cloud_config(cloud_config_hash: cloud_config(distribution: 'least_loaded'))
    deploy_simple_manifest(manifest_hash: manifest_hash)
    redeployed_instances = director.instances(deployment_name: 'my-deploy')

    expect(redeployed_instances.map(&:ips)).to match_array(original_instances.map(&:ips))
    expect(redeployed_instances.map(&:vm_cid)).to match_array(original_instances.map(&:vm_cid))

    manifest_hash['instance_groups'].first['instances'] = 4
    deploy_simple_manifest(manifest_hash: manifest_hash)

    expect(instance_ips_by_subnet).to eq('192.168.1' => 2, '192.168.2' => 2)
  end

  it 'fails the deploy when networks sharing a nic_group use different dynamic_ip_distribution values' do
    cloud_config_hash = cloud_config(distribution: 'least_loaded')
    cloud_config_hash['networks'] << SharedSupport::DeploymentManifestHelper.network(
      'name' => 'b',
      'subnets' => [SharedSupport::DeploymentManifestHelper.make_subnet(available_ips: 6, range: '192.168.3.0/24')],
    )
    upload_cloud_config(cloud_config_hash: cloud_config_hash)

    manifest_hash = SharedSupport::DeploymentManifestHelper.deployment_manifest(name: 'my-deploy', instances: 1)
    manifest_hash['instance_groups'].first['networks'] = [
      { 'name' => 'a', 'default' => %w[dns gateway], 'nic_group' => '1' },
      { 'name' => 'b', 'nic_group' => '1' },
    ]

    output = deploy_simple_manifest(manifest_hash: manifest_hash, failure_expected: true)
    expect(output).to include(
      "Instance group 'foobar' has networks in nic_group '1' with different dynamic_ip_distribution values: " \
      "'a' (least_loaded), 'b' (first_fit).",
    )
  end
end
