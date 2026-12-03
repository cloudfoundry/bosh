require 'bosh/director/deployment_plan/subnet_distribution/first_fit'
require 'bosh/director/deployment_plan/subnet_distribution/least_loaded'

module Bosh
  module Director
    module DeploymentPlan
      # Selects how auto-allocated (dynamic) IPs on a manual network are distributed
      # across the subnets of an AZ. Chosen per manual network by the cloud-config
      # `dynamic_ip_distribution` property.
      module SubnetDistribution
        FIRST_FIT    = 'first_fit'.freeze
        LEAST_LOADED = 'least_loaded'.freeze
        DEFAULT      = FIRST_FIT
        ALLOWED      = [FIRST_FIT, LEAST_LOADED].freeze

        # Builds the strategy for `name` (a network's dynamic_ip_distribution value). ManualNetwork.parse
        # already rejects unknown values; nil selects the default and any other unknown value
        # still fails loud rather than silently falling back.
        def self.build(name, networks:)
          case name
          when nil, FIRST_FIT
            FirstFit.new
          when LEAST_LOADED
            LeastLoaded.new(networks)
          else
            raise ValidationInvalidValue,
                  "Invalid dynamic_ip_distribution '#{name}', valid values are: #{ALLOWED.join(', ')}"
          end
        end
      end
    end
  end
end
