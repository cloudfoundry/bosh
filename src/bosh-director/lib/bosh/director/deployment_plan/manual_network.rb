module Bosh::Director
  module DeploymentPlan
    ##
    # Represents a explicitly configured network.
    class ManualNetwork < NetworkWithSubnets
      extend ValidationHelper
      include IpUtil

      attr_accessor :subnets
      attr_reader :dynamic_ip_distribution

      def self.parse(network_spec, availability_zones, logger)
        name = safe_property(network_spec, 'name', class: String)
        managed = Config.network_lifecycle_enabled? && safe_property(network_spec, 'managed', default: false)
        dynamic_ip_distribution = parse_dynamic_ip_distribution(network_spec, name)
        subnet_specs = safe_property(network_spec, 'subnets', class: Array)
        subnets = []
        prefix = nil
        subnet_specs.each do |subnet_spec|
          new_subnet = ManualNetworkSubnet.parse(name, subnet_spec, availability_zones, managed)
          subnets.each do |subnet|
            raise NetworkOverlappingSubnets, "Network '#{name}' has overlapping subnets" if subnet.overlaps?(new_subnet)
            if prefix != subnet.prefix
              raise NetworkPrefixSizesDiffer, "Network '#{name}' has subnets that define different prefixes"
            end
          end
          if prefix.nil?
            prefix = new_subnet.prefix
          end
          subnets << new_subnet
        end
        validate_all_subnets_use_azs(subnets, name)
        new(name, subnets, prefix, logger, managed, dynamic_ip_distribution: dynamic_ip_distribution)
      end

      def self.parse_dynamic_ip_distribution(network_spec, name)
        distribution = safe_property(network_spec, 'dynamic_ip_distribution',
                                     class: String, default: SubnetDistribution::DEFAULT)
        return distribution if SubnetDistribution::ALLOWED.include?(distribution)

        raise NetworkInvalidProperty,
              "Network '#{name}' has invalid 'dynamic_ip_distribution' '#{distribution}', " \
              "valid values are: #{SubnetDistribution::ALLOWED.join(', ')}"
      end

      def managed?
        @managed
      end

      def initialize(name, subnets, prefix, logger, managed = false, dynamic_ip_distribution: SubnetDistribution::DEFAULT)
        super(name, TaggedLogger.new(logger, 'network-configuration'))
        @subnets = subnets
        @prefix = prefix.to_s
        @managed = managed
        @dynamic_ip_distribution = dynamic_ip_distribution
      end

      ##
      # Returns the network settings for the specific reservation.
      #
      # @param [NetworkReservation] reservation
      # @param [Array<String>] default_properties
      # @return [Hash] network settings that will be passed to the BOSH Agent
      def network_settings(reservation, default_properties = REQUIRED_DEFAULTS, availability_zone = nil)
        unless reservation.ip
          raise NetworkReservationIpMissing,
                "Can't generate network settings without an IP"
        end

        ip_or_cidr = reservation.ip
        subnet = find_subnet_containing(reservation.ip)

        unless subnet
          raise NetworkReservationInvalidIp, "Provided IP '#{ip_or_cidr}' does not belong to any subnet"
        end

        unless subnet.prefix.to_i == ip_or_cidr.prefix.to_i
          raise NetworkReservationInvalidPrefix, "Subnet Prefix #{subnet.prefix} and ip reservation prefix #{ip_or_cidr.prefix} do not match"
        end

        config = {
          "type" => "manual",
          "ip" => ip_or_cidr.base_addr,
          "prefix" => ip_or_cidr.prefix.to_s,
          "netmask" => subnet.netmask,
          "cloud_properties" => subnet.cloud_properties
        }

        if default_properties
          config["default"] = default_properties.sort
        end

        nic_group = reservation.nic_group
        if nic_group
          config["nic_group"] = nic_group.to_s
        end

        config["dns"] = subnet.dns if subnet.dns
        config["gateway"] = subnet.gateway.base_addr if subnet.gateway
        config
      end

      def ip_type(cidr_ip)
        static_ips = @subnets.map { |subnet| subnet.static_ips.to_a }.flatten
        ip_in_array?(cidr_ip, static_ips) ? :static : :dynamic
      end

      def find_az_names_for_ip(ip)
        subnet = find_subnet_containing(ip)
        if subnet
          subnet.availability_zone_names
        end
      end

      def manual?
        true
      end

      # @param [Integer, IPAddr, String] ip
      # @yield the subnet that contains the IP.
      def find_subnet_containing(ip)
        @subnets.find { |subnet| subnet.range.include?(ip) }
      end

      private

      def self.validate_all_subnets_use_azs(subnets, network_name)
        subnets_with_azs = []
        subnets_without_azs = []
        subnets.each do |subnet|
          if subnet.availability_zone_names.to_a.empty?
            subnets_without_azs << subnet
          else
            subnets_with_azs << subnet
          end
        end

        if subnets_with_azs.size > 0 && subnets_without_azs.size > 0
          raise JobInvalidAvailabilityZone,
            "Subnets on network '#{network_name}' must all either specify availability zone or not"
        end
      end
    end
  end
end
