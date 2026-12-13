require 'spec_helper'

describe Bosh::Director::DeploymentPlan::ManualNetwork do
  let(:cloud_config_hash) do
    cloud_config = SharedSupport::DeploymentManifestHelper.simple_cloud_config
    cloud_config['networks'].first['subnets'].first['range'] = network_range
    cloud_config['networks'].first['subnets'].first['reserved'] << '192.168.1.3'
    cloud_config['networks'].first['subnets'].first['static'] = static_ips
    cloud_config
  end
  let(:cloud_config_hash_ipv6) do
    cloud_config = SharedSupport::DeploymentManifestHelper.simple_cloud_config_ipv6
    cloud_config['networks'].first['subnets'].first['range'] = network_range_ipv6
    cloud_config['networks'].first['subnets'].first['reserved'] << '2001:db8::3'
    cloud_config['networks'].first['subnets'].first['static'] = static_ips
    cloud_config
  end
  let(:manifest_hash) do
    manifest = SharedSupport::DeploymentManifestHelper.minimal_manifest
    manifest['stemcells'].first['version'] = 1
    manifest
  end
  let(:manifest) { Bosh::Director::Manifest.new(manifest_hash, YAML.dump(manifest_hash), cloud_config_hash, nil) }
  let(:network_range) { '192.168.1.0/24' }
  let(:network_range_ipv6) { '2001:db8::/32' }
  let(:static_ips) { [] }
  let(:network_spec) { cloud_config_hash['networks'].first }
  let(:network_spec_ipv6) { cloud_config_hash_ipv6['networks'].first }
  let(:planner_factory) do
    Bosh::Director::DeploymentPlan::PlannerFactory.create(Bosh::Director::Config.logger)
  end
  let(:deployment_plan) do
    cloud_configs = [FactoryBot.create(:models_config_cloud, content: YAML.dump(cloud_config_hash))]
    planner = planner_factory.create_from_manifest(manifest, cloud_configs, [], {})
    stemcell = Bosh::Director::DeploymentPlan::Stemcell.parse(manifest_hash['stemcells'].first)
    planner.add_stemcell(stemcell)
    planner
  end
  let(:instance_model) { FactoryBot.create(:models_instance) }

  let(:manual_network) do
    Bosh::Director::DeploymentPlan::ManualNetwork.parse(
      network_spec,
      [
        Bosh::Director::DeploymentPlan::AvailabilityZone.new('zone_1', {}),
        Bosh::Director::DeploymentPlan::AvailabilityZone.new('zone_2', {}),
      ],
      per_spec_logger,
    )
  end

  let(:manual_network_ipv6) do
    Bosh::Director::DeploymentPlan::ManualNetwork.parse(
      network_spec_ipv6,
      [
        Bosh::Director::DeploymentPlan::AvailabilityZone.new('zone_1', {}),
        Bosh::Director::DeploymentPlan::AvailabilityZone.new('zone_2', {}),
      ],
      per_spec_logger,
    )
  end

  let(:mock_client) do
    instance_double(Bosh::Director::ConfigServer::ConfigServerClient)
  end
  let(:mock_client_factory) do
    double(Bosh::Director::ConfigServer::ClientFactory)
  end
  let(:interpolated_tags) do
    {}
  end

  before do
    allow(Bosh::Director::ConfigServer::ClientFactory).to receive(:create)
      .and_return(mock_client_factory)
    allow(mock_client_factory).to receive(:create_client)
      .and_return(mock_client)
    allow(mock_client).to receive(:interpolate_with_versioning)
      .and_return(interpolated_tags)

    release = FactoryBot.create(:models_release, name: 'bosh-release')
    template = FactoryBot.create(:models_template,
      name: 'foobar',
      release: release,
    )
    release_version = FactoryBot.create(:models_release_version,
      version: '0.1-dev',
      release: release,
    )
    release_version.add_template(template)
  end

  describe :initialize do
    it 'should parse subnets' do
      expect(manual_network.subnets.size).to eq(1)
      subnet = manual_network.subnets.first
      expect(subnet).to be_an_instance_of Bosh::Director::DeploymentPlan::ManualNetworkSubnet
      expect(subnet.network_name).to eq(manual_network.name)
      expect(manual_network.managed?).to eq(false)
      expect(subnet.range).to eq(IPAddr.new('192.168.1.0/24'))
    end

    context 'when network is managed' do
      let(:network_spec) do
        cloud_config_hash['networks'].first['managed'] = true
        cloud_config_hash['networks'].first
      end

      it 'should set the managed property for managed networks' do
        allow(Bosh::Director::Config).to receive(:network_lifecycle_enabled?).and_return(true)
        network_spec['managed'] = true
        network_spec['subnets'].first['name'] = 'some-subnet'
        expect(manual_network).to be_managed
        expect(manual_network.subnets.size).to eq(1)
        subnet = manual_network.subnets.first
        expect(subnet).to be_an_instance_of Bosh::Director::DeploymentPlan::ManualNetworkSubnet
        expect(subnet.network_name).to eq(manual_network.name)
        expect(subnet.range).to eq(IPAddr.new('192.168.1.0/24'))
      end
    end

    describe 'dynamic_ip_distribution' do
      it 'defaults to first_fit' do
        expect(manual_network.dynamic_ip_distribution).to eq('first_fit')
      end

      %w[first_fit least_loaded].each do |value|
        it "accepts '#{value}'" do
          network_spec['dynamic_ip_distribution'] = value
          expect(manual_network.dynamic_ip_distribution).to eq(value)
        end
      end

      it 'raises an error for an unknown value' do
        network_spec['dynamic_ip_distribution'] = 'round_robin'
        expect { manual_network }.to raise_error(
          Bosh::Director::NetworkInvalidProperty,
          "Network 'a' has invalid 'dynamic_ip_distribution' 'round_robin', valid values are: first_fit, least_loaded",
        )
      end

      it 'raises an error for a non-string value' do
        network_spec['dynamic_ip_distribution'] = true
        expect { manual_network }.to raise_error(Bosh::Director::ValidationInvalidType)
      end
    end

    context 'when there are overlapping subnets' do
      let(:cloud_config_hash) do
        # Replacing manifest changes below with CC changes
        cloud_config = SharedSupport::DeploymentManifestHelper.simple_cloud_config
        cloud_config['networks'].first['subnets'].first['range'] = network_range
        cloud_config['networks'].first['subnets'].first['reserved'] << '192.168.1.3'
        cloud_config['networks'].first['subnets'].first['static'] = static_ips
        cloud_config['networks'].first['subnets'] << SharedSupport::DeploymentManifestHelper.subnet('range' => '192.168.1.0/28')
        cloud_config
      end

      it 'should raise an error' do
        expect do
          manual_network
        end.to raise_error(Bosh::Director::NetworkOverlappingSubnets)
      end
    end
  end

  describe :network_settings do
    before do
      # manual_network needs to be evaluated before instance_model for unclear reasons
      manual_network
      manual_network_ipv6
    end
    it 'should provide the network settings from the subnet' do
      reservation = Bosh::Director::DesiredNetworkReservation.new_static(
        instance_model,
        manual_network,
        '192.168.1.2',
      )

      expect(manual_network.network_settings(reservation, [])).to eq(
        'type' => 'manual',
        'ip' => '192.168.1.2',
        'prefix' => '32',
        'netmask' => '255.255.255.0',
        'cloud_properties' => {},
        'gateway' => '192.168.1.1',
        'dns' => ['192.168.1.1', '192.168.1.2'],
        'default' => [],
      )
    end

    it 'should provide the network settings from the subnet for ipv6' do
      reservation = Bosh::Director::DesiredNetworkReservation.new_static(
        instance_model,
        manual_network_ipv6,
        '2001:db8::2',
      )

      expect(manual_network_ipv6.network_settings(reservation, [])).to eq(
        'type' => 'manual',
        'ip' => '2001:db8::2',
        'prefix' => '128',
        'netmask' => 'ffff:ffff:0000:0000:0000:0000:0000:0000',
        'cloud_properties' => {},
        'gateway' => '2001:db8::1',
        'dns' => ['fd00:ec2::253'],
        'default' => [],
      )
    end

    it 'should set the defaults' do
      reservation = Bosh::Director::DesiredNetworkReservation.new_static(
        instance_model,
        manual_network,
        '192.168.1.2',
      )

      expect(manual_network.network_settings(reservation)).to eq(
        'type' => 'manual',
        'ip' => '192.168.1.2',
        'prefix' => '32',
        'netmask' => '255.255.255.0',
        'cloud_properties' => {},
        'gateway' => '192.168.1.1',
        'dns' => ['192.168.1.1', '192.168.1.2'],
        'default' => %w[dns gateway],
      )
    end

    context 'when a prefix is maintained for a subnet' do
      let(:network_spec) do
        cloud_config_hash['networks'].first['subnets'].first['prefix'] = '30'
        cloud_config_hash['networks'].first
      end

      it 'should set the correct prefix' do
        reservation = Bosh::Director::DesiredNetworkReservation.new_static(
          instance_model,
          manual_network,
          '192.168.1.2',
        )

        expect(manual_network.network_settings(reservation)).to eq(
          'type' => 'manual',
          'ip' => '192.168.1.0',
          'prefix' => '30',
          'netmask' => '255.255.255.0',
          'cloud_properties' => {},
          'gateway' => '192.168.1.1',
          'dns' => ['192.168.1.1', '192.168.1.2'],
          'default' => %w[dns gateway],
        )
      end
    end

    it 'should fail when there is no IP' do
      reservation = Bosh::Director::DesiredNetworkReservation.new_dynamic(
        instance_model,
        manual_network,
      )

      expect do
        manual_network.network_settings(reservation)
      end.to raise_error(/without an IP/)
    end
  end

  describe 'azs' do
    let(:network_spec) do
      SharedSupport::DeploymentManifestHelper.network.merge(
        'subnets' => [
          {
            'range' => '10.1.0.0/24',
            'gateway' => '10.1.0.1',
            'az' => 'zone_1',
          },
          {
            'range' => '10.2.0.0/24',
            'gateway' => '10.2.0.1',
            'az' => 'zone_2',
          },
          {
            'range' => '10.4.0.0/24',
            'gateway' => '10.4.0.1',
            'az' => 'zone_1',
          },
        ],
      )
    end

    it 'returns availability zones specified by subnets' do
      expect(manual_network.availability_zones).to eq %w[zone_1 zone_2]
    end
  end

  describe 'validate_has_job' do
    let(:network_spec) do
      SharedSupport::DeploymentManifestHelper.network.merge(
        'subnets' => [
          {
            'range' => '10.1.0.0/24',
            'gateway' => '10.1.0.1',
            'az' => 'zone_1',
          },
          {
            'range' => '10.2.0.0/24',
            'gateway' => '10.2.0.1',
            'az' => 'zone_2',
          },
        ],
      )
    end

    it 'is true when all availability zone names are contained by subnets' do
      expect(manual_network.has_azs?([])).to eq(true)
      expect(manual_network.has_azs?(['zone_1'])).to eq(true)
      expect(manual_network.has_azs?(['zone_2'])).to eq(true)
      expect(manual_network.has_azs?(%w[zone_1 zone_2])).to eq(true)
    end

    it 'is false when any availability zone are not contained by a subnet' do
      azs = %w[zone_1 zone_3 zone_2 zone_4]
      expect(manual_network.has_azs?(azs)).to eq(false)
    end

    it 'returns false when there are no subnets without az' do
      expect(manual_network.has_azs?([nil])).to eq(false)
    end

    it 'returns false when there are no subnets without az' do
      expect(manual_network.has_azs?(nil)).to eq(false)
    end

    context 'when there are no subnets' do
      let(:network_spec) do
        SharedSupport::DeploymentManifestHelper.network.merge(
          'subnets' => [],
        )
      end

      it 'returns true when az is nil' do
        expect(manual_network.has_azs?(nil)).to eq(true)
      end
    end
  end

  context 'when any subnet has AZs, then all subnets must contain AZs' do
    let(:network_spec) do
      SharedSupport::DeploymentManifestHelper.network.merge(
        'subnets' => [
          {
            'range' => '10.10.1.0/24',
            'gateway' => '10.10.1.1',
            'az' => 'zone_1',
          },
          {
            'range' => '10.10.2.0/24',
            'gateway' => '10.10.2.1',
          },
        ],
      )
    end

    it 'raises an error' do
      expect { manual_network }.to raise_error(
        Bosh::Director::JobInvalidAvailabilityZone,
        "Subnets on network 'a' must all either specify availability " \
        'zone or not',
      )
    end
  end
end
